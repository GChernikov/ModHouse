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

// newProject builds modules core, reports (depends on core and secret), secret (exposes
// only secret_pub) and bad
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
		// Comments around the query and after its `;`.
		"core/tests/contracts/users_p32.sql": "-- parameters\nSELECT * FROM users_p32(from = 0); -- the end\n",
		"bad/tests/contracts/users.csv":      "name,type\nscore,\"Decimal(10,2)\"\nnope,String\n",
		"bad/tests/contracts/report_p.csv":   "name,type\n",
		// Two statements in one file; a JSONEachRow and a CSVWithNames file.
		"core/tests/scenarios/basic/given/01_stale.sql":   "INSERT INTO users VALUES (99, 'stale', 0);\nTRUNCATE TABLE users;\n",
		"core/tests/scenarios/basic/given/02_users.jsonl": `{"id":1,"name":"a","score":1.5}` + "\n" + `{"id":2,"name":"b","score":2}` + "\n",
		"core/tests/scenarios/basic/given/03_users.csv":   "id,name,score\n3,c,0.25\n",
		"core/tests/scenarios/basic/given/04_reload.sql":  "SYSTEM RELOAD DICTIONARY users_dict",
		"core/tests/scenarios/basic/expect/count.sql":     "SELECT count() FROM users",
		"core/tests/scenarios/basic/expect/count.csv":     "\"count()\"\n3\n",
		"core/tests/scenarios/basic/expect/rows.sql":      "SELECT id, name, score FROM users ORDER BY id; -- every row\n",
		"core/tests/scenarios/basic/expect/rows.csv":      "\"id\",\"name\",\"score\"\n1,\"a\",1.5\n2,\"b\",2\n3,\"c\",0.25\n",
		"core/tests/scenarios/basic/expect/dict.sql":      "SELECT dictGet('users_dict', 'name', toUInt64(2)) AS name",
		"core/tests/scenarios/basic/expect/dict.csv":      "\"name\"\n\"b\"\n",
		"core/tests/scenarios/basic/expect/missing.sql":   "SELECT * FROM no_such_table",
		"core/tests/scenarios/basic/expect/missing.error": "UNKNOWN_TABLE\n",
		"core/tests/scenarios/basic/teardown.sql":         "SELECT 1",
		// Results that differ.
		"core/tests/scenarios/failing/expect/wrong.sql":   "SELECT 1 AS x",
		"core/tests/scenarios/failing/expect/wrong.csv":   "\"x\"\n2\n",
		"core/tests/scenarios/failing/expect/crlf.sql":    "SELECT 1 AS x",
		"core/tests/scenarios/failing/expect/crlf.csv":    "\"x\"\r\n1\r\n",
		"core/tests/scenarios/failing/expect/error.sql":   "SELECT 1",
		"core/tests/scenarios/failing/expect/error.error": "UNKNOWN_TABLE",
		"core/tests/scenarios/failing/expect/other.sql":   "SELECT * FROM no_such_table",
		"core/tests/scenarios/failing/expect/other.error": "UNKNOWN_DATABASE",
		"core/tests/scenarios/failing/expect/nothing.sql": "SELECT 1",
		// A column with a typo in a data file, a SET: the given/ step fails.
		"core/tests/scenarios/typo/given/01_users.csv":   "id,nane\n1,a\n",
		"core/tests/scenarios/typo/expect/count.sql":     "SELECT count() FROM users",
		"core/tests/scenarios/typo/expect/count.csv":     "\"count()\"\n1\n",
		"core/tests/scenarios/with_set/given/01_set.sql": "SELECT 1;\nSET max_threads = 1;\n",
		"secret/module.yaml":                             "exposes: [secret_pub]\n",
		"secret/schema/01_table/secret_t.sql":            "CREATE TABLE IF NOT EXISTS secret_t@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"secret/schema/01_table/secret_pub.sql":          "CREATE TABLE IF NOT EXISTS secret_pub@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"reports/module.yaml":                            "depends_on: [core, secret]\n",
		"reports/schema/01_table/daily.sql":              "CREATE TABLE IF NOT EXISTS daily@on (id UInt64, name String) ENGINE = MergeTree ORDER BY id",
		"reports/schema/03_view/report_p.sql":            "CREATE OR REPLACE VIEW report_p@on AS SELECT id FROM users_v WHERE id > {min:UInt64}",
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
		s.HTTP = &modtest.HTTP{URL: p.env.HTTPURL, User: u.User.Username(), Password: pw}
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
		"core/scenario/basic/count", "core/scenario/basic/rows", "core/scenario/basic/dict",
		"core/scenario/basic/missing",
		"core/dependencies/users_dict", "core/dependencies/users_v",
		"reports/dependencies/daily_mv", "reports/dependencies/report_p", "reports/dependencies/report_pub", "reports/dependencies/report_nested", "bad/smoke/bad_v",
	}
	if p.oldAnalyzer {
		pass = append(pass, "reports/dependencies/report_old")
	}
	for _, c := range pass {
		failure, ok := got[c]
		if !ok || failure != "" {
			t.Errorf("case %s: present %v, failure %q", c, ok, failure)
		}
	}
	fail := map[string]string{
		"core/scenario/failing/wrong":        "core/tests/scenarios/failing/expect/wrong.csv; - expected, + actual:\n  \"x\"\n- 2\n+ 1",
		"core/scenario/failing/crlf":         "differs only by CRLF line ends",
		"core/scenario/failing/error":        "the query succeeded; error.error expects UNKNOWN_TABLE",
		"core/scenario/failing/other":        "error UNKNOWN_TABLE (code 60), other.error expects UNKNOWN_DATABASE",
		"core/scenario/failing/nothing":      "no expected result: write nothing.csv or nothing.error, or run modhouse test --update",
		"core/scenario/typo":                 "core/tests/scenarios/typo/given/01_users.csv: Code: ",
		"core/scenario/with_set":             "core/tests/scenarios/with_set/given/01_set.sql, statement 2 (line 2): SET acts on its own request only",
		"bad/contract/users":                 "column score is Decimal(10, 2), the contract says Decimal(10,2)\ncolumn nope not found",
		"bad/contract/report_p":              "DESCRIBE", // a parameterised view without its query
		"bad/smoke/missing_v":                "not found",
		"bad/dependencies/bad_v":             "depends on users of module core",
		"bad/dependencies/bad_p":             "depends on users_v of module core",
		"bad/dependencies/bad_dict":          "depends on users_dict of module core",
		"bad/dependencies/bad_mv":            "depends on users of module core",
		"bad/dependencies/bad_old_mv":        "depends on users of module core",
		"reports/dependencies/report_secret": "secret does not expose",
	}
	if !p.oldAnalyzer {
		delete(fail, "bad/dependencies/bad_old_mv")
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
	if _, ok := got["core/scenario/basic/count"]; ok || rep.Failures() != 1 || got["reports/dependencies/report_secret"] == "" {
		t.Fatalf("read-only run: %v", got)
	}

	// rules.module_dependencies: warning reports the layer case and does not fail it.
	opts := s.Options
	s.Options = append(slices.Clone(opts), engine.WithRuleLevel("module_dependencies", engine.LevelWarning))
	if rep, err = s.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w := warnings(rep)["reports/dependencies/report_secret"]; rep.Failures() != 0 || w == "" {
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

// TestUpdate: Update writes the result of a query without one and of a changed one,
// leaves an equal result alone, and refuses a result that differs between two runs.
func TestUpdate(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	s := p.suite(t)
	if s.HTTP == nil {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set")
	}
	dir := "core/tests/scenarios/basic/expect/"
	delete(p.fs, dir+"count.csv")
	p.fs[dir+"dict.csv"] = &fstest.MapFile{Data: []byte("\"name\"\n\"old\"\n")}
	p.fs[dir+"unstable.sql"] = &fstest.MapFile{Data: []byte("SELECT rand() AS r")}
	written := map[string]string{}
	s.Modules, s.Update = []string{"core"}, true
	s.Write = func(path string, data []byte) error {
		written[path] = string(data)

		return nil
	}
	rep, err := s.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The results of scenario failing are written too: rows.csv, equal, is not.
	failing := "core/tests/scenarios/failing/expect/"
	if len(written) != 5 || written[dir+"count.csv"] != "\"count()\"\n3\n" || written[dir+"dict.csv"] != "\"name\"\n\"b\"\n" ||
		written[failing+"nothing.csv"] != "\"1\"\n1\n" || !slices.Equal(rep.Updated, []string{
		dir + "count.csv", dir + "dict.csv", failing + "crlf.csv", failing + "nothing.csv", failing + "wrong.csv",
	}) {
		t.Fatalf("written %q, updated %v", written, rep.Updated)
	}
	if f := cases(rep)["core/scenario/basic/unstable"]; !strings.Contains(f, "the result differs between two runs") {
		t.Fatalf("unstable: %q", f)
	}
}

// TestConsumerContracts: the queries of a consumer (tests/contracts/<consumer>/) are
// described with their parameters, the default value of each type from the server or
// the value of .params; with Reads a query that reads a module outside the dependencies
// of its own fails, and nothing reads the logs without it.
func TestConsumerContracts(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	app := "reports/tests/contracts/billing/"
	for name, content := range map[string]string{
		app + "users.sql": "-- as the application runs it\nSELECT id, name FROM users_v WHERE id > {min:UInt64} " +
			"AND name != {n:String}\n",
		app + "users.csv":    "name,type\nid,UInt64\nname,String\n",
		app + "period.sql":   "SELECT count() AS c FROM report_p(min = {m:UInt64})",
		app + "period.csv":   "name,type\nc,UInt64\n",
		app + "compiles.sql": "SELECT id FROM daily",
		app + "types.sql": "SELECT {a:Nullable(String)} AS a, {b:Array(String)} AS b, {c:Map(String, UInt8)} AS c, " +
			"{d:Tuple(x UInt8, y String)} AS d, {e:Enum8('a' = 1, 'b' = 2)} AS e, {f:DateTime64(3)} AS f, " +
			"{g:LowCardinality(String)} AS g, {h:Decimal(18, 2)} AS h, {i:UUID} AS i",
		app + "types.csv": "name,type\na,Nullable(String)\nb,Array(String)\nd,\"Tuple(x UInt8, y String)\"\n" +
			"h,\"Decimal(18, 2)\"\n",
		app + "scale.sql":                      "SELECT toDecimal64(1, {s:UInt8}) AS v",
		app + "scale.csv":                      "name,type\nv,\"Decimal(18, 4)\"\n",
		app + "scale.params":                   "name,value\ns,4\n",
		app + "table.sql":                      "SELECT id FROM {t:Identifier}",
		app + "named.sql":                      "SELECT id FROM {t:Identifier}",
		app + "named.params":                   "name,value\nt,users_v\n",
		app + "typo.sql":                       "SELECT 1 AS x",
		app + "typo.params":                    "name,value\nzz,1\n",
		app + "broken.sql":                     "SELECT nope FROM users_v",
		app + "retyped.sql":                    "SELECT id FROM users_v",
		app + "retyped.csv":                    "name,type\nid,String\n",
		"core/tests/contracts/app/foreign.sql": "SELECT id FROM daily",
	} {
		p.fs[name] = &fstest.MapFile{Data: []byte(content)}
	}
	s := p.suite(t)
	s.NoScenarios = true
	s.Options = append(s.Options, engine.WithRuleLevel("module_dependencies", engine.LevelDisabled))
	pass := []string{
		"reports/contract/billing/users", "reports/contract/billing/period", "reports/contract/billing/compiles",
		"reports/contract/billing/types", "reports/contract/billing/scale", "reports/contract/billing/named",
	}
	fail := map[string]string{
		"reports/contract/billing/table":   "parameter {t:Identifier} has no default value: give it in the .params file",
		"reports/contract/billing/typo":    "parameter zz of the .params file is not used by the query",
		"reports/contract/billing/broken":  "DESCRIBE: ",
		"reports/contract/billing/retyped": "column id is UInt64, the contract says String",
		"bad/contract/users":               "column nope not found",
		"bad/contract/report_p":            "DESCRIBE",
		"bad/smoke/missing_v":              "not found",
	}
	check := func(rep *modtest.Report, fail map[string]string) {
		t.Helper()
		got := cases(rep)
		for _, c := range pass {
			if failure, ok := got[c]; !ok || failure != "" {
				t.Errorf("case %s: present %v, failure %q", c, ok, failure)
			}
		}
		for c, want := range fail {
			if !strings.Contains(got[c], want) {
				t.Errorf("case %s: failure %q, want %q", c, got[c], want)
			}
		}
		if rep.Failures() != len(fail) {
			t.Errorf("%d failures, want %d: %v", rep.Failures(), len(fail), got)
		}
	}
	rep, err := s.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check(rep, fail) // core/contract/app/foreign passes: no reads taken

	s.Reads = true
	if rep, err = s.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	fail["core/contract/app/foreign"] = "the query reads daily of module reports, which is not in depends_on of " +
		"core: add it to module.yaml of core"
	check(rep, fail)
}
