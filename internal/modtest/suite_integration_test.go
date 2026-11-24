//go:build integration

package modtest_test

import (
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/modtest"
)

type project struct {
	env chtest.Env
	db  *sql.DB
	fs  fstest.MapFS
	// oldAnalyzer: the server can turn the analyzer off (refused from 26.9, code 452;
	// 26.10 accepts the setting and ignores it); the objects that turn it off exist only
	// then.
	oldAnalyzer bool
}

// oldAnalyzerFiles turn the analyzer off.
var oldAnalyzerFiles = []string{"reports/schema/03_view/report_old.sql", "bad/schema/04_mv/bad_old_mv.sql"}

// newProject builds modules core, reports (depends on core and secret), secret (only
// secret_pub public) and bad
// (no depends_on) and creates their schema with plain SQL, without modhouse.
func newProject(t *testing.T) *project {
	t.Helper()
	env, conn := chtest.NewDatabase(t, chtest.LoadEnv(t))
	p := &project{env: env, db: conn, fs: fstest.MapFS{}}
	_, err := conn.ExecContext(t.Context(), "SELECT 1 SETTINGS allow_experimental_analyzer = 0")
	p.oldAnalyzer = err == nil
	for name, content := range map[string]string{
		"core/schema/01_table/users.sql": "CREATE TABLE IF NOT EXISTS users@on (id UInt64, name String, " +
			"score Decimal(10, 2)) ENGINE = MergeTree ORDER BY id",
		"core/schema/02_dict/users_dict.sql": "CREATE DICTIONARY IF NOT EXISTS users_dict@on (id UInt64, name String) " +
			"PRIMARY KEY id SOURCE(CLICKHOUSE(TABLE 'users' DB '${CH_DB}' USER 'default' PASSWORD 'modhouse')) " +
			"LIFETIME(0) LAYOUT(HASHED())",
		"core/schema/03_view/users_v.sql": "CREATE OR REPLACE VIEW users_v@on AS SELECT id, name FROM users",
		"core/schema/03_view/users_p32.sql": "CREATE OR REPLACE VIEW users_p32@on AS SELECT id FROM users " +
			"WHERE id > {from:UInt32}",
		"core/tests/contracts/users_v.csv":   "name,type\nid,UInt64\nname,String\n",
		"core/tests/contracts/users_p32.csv": "name,type\nid,UInt64\n",
		"core/tests/contracts/users_p32.sql": "SELECT * FROM users_p32(from = 0);\n",
		"bad/tests/contracts/users.csv":      "name,type\nscore,\"Decimal(10,2)\"\nnope,String\n",
		"bad/tests/contracts/report_p.csv":   "name,type\n",
		"core/tests/scenarios/basic/scenario.yaml": `name: basic
setup: ["INSERT INTO users VALUES (99, 'stale', 0)", "TRUNCATE TABLE users"]
fixtures:
  - {name: users, table: users, file: fixtures/users.jsonl}
  - {name: none, table: users, file: fixtures/empty.jsonl}
after_fixtures: ["SYSTEM RELOAD DICTIONARY users_dict"]
checks:
  - {name: count, query: "SELECT count() FROM users", expected: "2"}
  - {name: rows, query: "SELECT id, name FROM users ORDER BY id", expected_rows: [["1", "a"], ["2", "b"]]}
  - {name: rows file, query_file: assertions/names.sql, expected_rows_file: expected/names.json}
  - {name: json, query: "SELECT id, score FROM users ORDER BY id", expected_json_file: expected/scores.json}
  - {name: dict, query: "SELECT dictGet('users_dict', 'name', toUInt64(2))", expected: b}
`,
		"core/tests/scenarios/basic/fixtures/users.jsonl": `{"id":1,"name":"a","score":1.5}` + "\n" +
			`{"id":2,"name":"b","score":2}`,
		"core/tests/scenarios/basic/fixtures/empty.jsonl": " \n",
		"core/tests/scenarios/basic/assertions/names.sql": "SELECT name FROM users_v ORDER BY id",
		"core/tests/scenarios/basic/expected/names.json":  `[["a"], ["b"]]`,
		"core/tests/scenarios/basic/expected/scores.json": `[{"id": 1, "score": 1.5}, {"id": 2, "score": 2}]`,
		"core/tests/scenarios/failing.yml":                "checks:\n  - {name: wrong, query: SELECT 1, expected: \"2\"}\n",
		"secret/module.yaml":                              "public: [secret_pub]\n",
		"secret/schema/01_table/secret_t.sql":             "CREATE TABLE IF NOT EXISTS secret_t@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"secret/schema/01_table/secret_pub.sql":           "CREATE TABLE IF NOT EXISTS secret_pub@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"reports/module.yaml":                             "depends_on: [core, secret]\n",
		"reports/schema/01_table/daily.sql":               "CREATE TABLE IF NOT EXISTS daily@on (id UInt64, name String) ENGINE = MergeTree ORDER BY id",
		"reports/schema/03_view/report_p.sql":             "CREATE OR REPLACE VIEW report_p@on AS SELECT id FROM users_v WHERE id > {min:UInt64}",
		// With from = 0 the argument of users_p32 is negative: explained with now().
		"reports/schema/03_view/report_nested.sql": "CREATE OR REPLACE VIEW report_nested@on AS " +
			"SELECT id FROM users_p32(from = {from:UInt64} - 100)",
		"reports/schema/03_view/report_secret.sql": "CREATE OR REPLACE VIEW report_secret@on AS SELECT id FROM secret_t",
		"reports/schema/03_view/report_pub.sql":    "CREATE OR REPLACE VIEW report_pub@on AS SELECT id FROM secret_pub",
		// A query that turns the analyzer off cannot be explained by 25.x: skipped there.
		"reports/schema/03_view/report_old.sql": "CREATE OR REPLACE VIEW report_old@on AS SELECT id FROM users " +
			"SETTINGS allow_experimental_analyzer = 0",
		"reports/schema/04_mv/daily_mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS daily_mv@on TO daily AS " +
			"SELECT id, dictGet('users_dict', 'name', id) AS name FROM users",
		"bad/schema/01_table/bad_src.sql": "CREATE TABLE IF NOT EXISTS bad_src@on (id UInt64, name String, " +
			"score Decimal(10, 2)) ENGINE = MergeTree ORDER BY id",
		"bad/schema/03_view/bad_v.sql": "CREATE OR REPLACE VIEW bad_v@on AS SELECT id FROM bad_src WHERE id IN (SELECT id FROM users)",
		"bad/schema/03_view/bad_p.sql": "CREATE OR REPLACE VIEW bad_p@on AS SELECT id FROM users_v WHERE id > {min:UInt64}",
		"bad/schema/03_view/bad_dict.sql": "CREATE OR REPLACE VIEW bad_dict@on AS " +
			"SELECT dictGetString('users_dict', 'name', id) AS n FROM bad_src",
		"bad/schema/04_mv/bad_mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS bad_mv@on TO users AS SELECT id, name, score FROM bad_src",
		// Its TO target is checked also where its query cannot be explained.
		"bad/schema/04_mv/bad_old_mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS bad_old_mv@on TO users AS " +
			"SELECT id, name, score FROM bad_src SETTINGS allow_experimental_analyzer = 0",
		"bad/schema/03_view/missing_v.sql": "CREATE OR REPLACE VIEW missing_v@on AS SELECT 1",
	} {
		p.fs[name] = &fstest.MapFile{Data: []byte(content)}
	}
	if !p.oldAnalyzer {
		for _, f := range oldAnalyzerFiles {
			delete(p.fs, f)
		}
	}
	var db string
	if err := p.db.QueryRowContext(t.Context(), "SELECT currentDatabase()").Scan(&db); err != nil {
		t.Fatal(err)
	}
	on := ""
	if env.IsCluster() {
		on = " ON CLUSTER '" + env.Cluster + "'"
	}
	for _, m := range []string{"core", "secret", "reports", "bad"} {
		files, err := fs.Glob(p.fs, m+"/schema/*/*.sql")
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(files)
		for _, f := range files {
			if path.Base(f) == "missing_v.sql" {
				continue // declared, never created: a smoke failure
			}
			q := strings.ReplaceAll(strings.ReplaceAll(string(p.fs[f].Data), "@on", on), "${CH_DB}", db)
			if _, err := p.db.ExecContext(t.Context(), q); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
		}
	}

	return p
}

func (p *project) suite(t *testing.T) *modtest.Suite {
	t.Helper()
	s := &modtest.Suite{DB: p.db, FS: p.fs, TestEnvironment: true}
	if p.env.IsCluster() {
		s.Options = []engine.Option{engine.WithTopology(engine.Topology{Cluster: "{cluster}"})}
	}
	if p.env.HTTPURL != "" {
		u, err := url.Parse(p.env.DSN)
		if err != nil {
			t.Fatal(err)
		}
		pw, _ := u.User.Password()
		s.HTTP = &modtest.HTTP{
			URL: p.env.HTTPURL, User: u.User.Username(), Password: pw, Database: strings.TrimPrefix(u.Path, "/"),
		}
	}

	return s
}

func cases(rep *modtest.Report) map[string]string {
	out := make(map[string]string)
	for _, m := range rep.Modules {
		for _, c := range m.Cases {
			out[m.Name+"/"+c.Name] = c.Failure
		}
	}

	return out
}

func TestSuite(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	s := p.suite(t)
	if s.HTTP == nil {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set")
	}
	rep, err := s.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := cases(rep)
	pass := []string{
		"core/smoke/users", "core/smoke/users_dict", "core/smoke/users_v",
		"core/contract/users_v", "core/contract/users_p32",
		"core/scenario/basic/count", "core/scenario/basic/rows", "core/scenario/basic/rows file",
		"core/scenario/basic/json", "core/scenario/basic/dict",
		"core/layer/users_dict", "core/layer/users_v",
		"reports/layer/daily_mv", "reports/layer/report_p", "reports/layer/report_pub", "reports/layer/report_nested", "bad/smoke/bad_v",
	}
	if p.oldAnalyzer {
		pass = append(pass, "reports/layer/report_old")
	}
	for _, c := range pass {
		failure, ok := got[c]
		if !ok || failure != "" {
			t.Errorf("case %s: present %v, failure %q", c, ok, failure)
		}
	}
	fail := map[string]string{
		"core/scenario/failing.yml/wrong": `got="1" expected="2"`,
		"bad/contract/users":              "column score is Decimal(10, 2), the contract says Decimal(10,2)\ncolumn nope not found",
		"bad/contract/report_p":           "DESCRIBE", // a parameterised view without its query
		"bad/smoke/missing_v":             "not found",
		"bad/layer/bad_v":                 "depends on users owned by core",
		"bad/layer/bad_p":                 "depends on users_v owned by core",
		"bad/layer/bad_dict":              "depends on users_dict owned by core",
		"bad/layer/bad_mv":                "depends on users owned by core",
		"bad/layer/bad_old_mv":            "depends on users owned by core",
		"reports/layer/report_secret":     "not in the public list of secret",
	}
	if !p.oldAnalyzer {
		delete(fail, "bad/layer/bad_old_mv")
	}
	for c, want := range fail {
		if !strings.Contains(got[c], want) {
			t.Errorf("case %s: failure %q, want %q", c, got[c], want)
		}
	}
	if rep.Failures() != len(fail) {
		t.Errorf("%d failures, want %d: %v", rep.Failures(), len(fail), got)
	}
	// Nothing is skipped: the layer cases of views turning the analyzer off are checked
	// on every version (the graph scans the DDL instead of EXPLAIN QUERY TREE).
	for _, m := range rep.Modules {
		for _, c := range m.Cases {
			if c.Skipped != "" {
				t.Errorf("case %s/%s skipped: %s", m.Name, c.Name, c.Skipped)
			}
		}
	}
	// Teardown truncated the tables declared by the modules.
	var n uint64
	if err := p.db.QueryRowContext(t.Context(), "SELECT count() FROM users").Scan(&n); err != nil || n != 0 {
		t.Fatalf("users after the scenarios: %d rows (%v)", n, err)
	}
}

func TestSuiteSelectionAndSafety(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	if _, err := p.db.ExecContext(t.Context(), "INSERT INTO users VALUES (7, 'keep', 0)"); err != nil {
		t.Fatal(err)
	}
	s := p.suite(t)
	s.TestEnvironment = false
	s.Modules = []string{"reports"}
	if _, err := s.Execute(t.Context()); !errors.Is(err, modtest.ErrScenariosNotAllowed) {
		t.Fatalf("scenarios outside a test environment: %v", err)
	}
	var n uint64
	if err := p.db.QueryRowContext(t.Context(), "SELECT count() FROM users").Scan(&n); err != nil || n != 1 {
		t.Fatalf("refused run touched data: %d rows (%v)", n, err)
	}

	// Read-only checks run anywhere; reports selects core and secret too.
	s.NoScenarios = true
	rep, err := s.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(rep.Modules))
	for _, m := range rep.Modules {
		names = append(names, m.Name)
	}
	if !slices.Equal(names, []string{"core", "secret", "reports"}) {
		t.Fatalf("modules %v", names)
	}
	got := cases(rep)
	if _, ok := got["core/scenario/basic/count"]; ok || rep.Failures() != 1 || got["reports/layer/report_secret"] == "" {
		t.Fatalf("read-only run: %v", got)
	}

	// rules.module_dependencies: warning reports the layer case and does not fail it.
	opts := s.Options
	s.Options = append(slices.Clone(opts), engine.WithRuleLevel("module_dependencies", engine.LevelWarning))
	if rep, err = s.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w := warnings(rep)["reports/layer/report_secret"]; rep.Failures() != 0 || w == "" {
		t.Fatalf("module_dependencies warning: %d failures, warning %q", rep.Failures(), w)
	}

	// rules.module_dependencies: disabled drops the layer cases.
	s.Options = append(slices.Clone(opts), engine.WithRuleLevel("module_dependencies", engine.LevelDisabled))
	if rep, err = s.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	for c := range cases(rep) {
		if strings.Contains(c, "/layer/") {
			t.Fatalf("layer case %s with module_dependencies disabled", c)
		}
	}
}

// warnings maps module/case to the warning of every case of the report.
func warnings(rep *modtest.Report) map[string]string {
	out := make(map[string]string)
	for _, m := range rep.Modules {
		for _, c := range m.Cases {
			if c.Warning != "" {
				out[m.Name+"/"+c.Name] = c.Warning
			}
		}
	}

	return out
}
