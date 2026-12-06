package rules

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/state"
)

var update = flag.Bool("update", false, "rewrite testdata/*/want.txt")

// streaming are the streaming engines of the golden projects.
var streaming = []string{"Kafka", "FileLog", "NATS", "RabbitMQ"}

// TestGolden runs all built-in rules on every project in testdata/<case>/modules
// (cluster topology, default policies, vars KAFKA_BROKERS) and compares the violations
// with testdata/<case>/want.txt. schema_lock runs only in its own case: the other
// projects have no schema.lock.
func TestGolden(t *testing.T) {
	cases, err := filepath.Glob("testdata/*/modules")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no testdata")
	}
	for _, dir := range cases {
		name := filepath.Base(filepath.Dir(dir))
		t.Run(name, func(t *testing.T) {
			p, err := loader.Load(os.DirFS(dir), loader.Options{})
			if err != nil {
				t.Fatal(err)
			}
			c := &Context{
				Project:          p,
				Cluster:          true,
				Vars:             envsub.MapLookup(map[string]string{"KAFKA_BROKERS": "kafka:9092"}),
				StateTable:       state.DefaultTables().Like,
				Streaming:        func(engine string) bool { return slices.Contains(streaming, engine) },
				StreamingEngines: streaming,
			}
			if name == "naming" {
				// The recommended standard ({engine}_* for every stream), a broker with
				// a prefix of its own and a non-streaming engine.
				std := project.NamingStandards["recommended"]
				c.Naming = project.Naming{Kinds: std.Kinds, Roles: std.Roles, Engines: map[string]string{
					"RabbitMQ": "rmq_*", "Distributed": "dist_*",
				}}
			}
			rules := withoutLock()
			if name == "schema_lock" {
				rules = append(ProjectErrors(), All()...)
			}
			if name == "layers" {
				// Layers with raw by prefix and the others by the layer of the module,
				// mart refusing raw, the naming standard (the layer is read after the
				// kind prefix) and every model check.
				c.Layers = project.Layers{
					Order:    []string{project.LayerSource, "raw", "core", "mart", "export"},
					Prefixes: map[string][]string{"raw": {"raw_"}},
					Reads:    map[string][]string{"mart": {"core", "mart"}},
					Public:   []string{"mart", "export"},
				}
				c.Naming = project.NamingStandards["recommended"]
			}
			got := format(Run(c, rules)) + formatNotes(c.Notes())

			wantFile := filepath.Join(filepath.Dir(dir), "want.txt")
			if *update {
				if err := os.WriteFile(wantFile, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(wantFile)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("violations differ (run with -update to accept)\n--- got\n%s--- want\n%s", got, want)
			}
		})
	}
}

func format(vs []Violation) string {
	var b strings.Builder
	for _, v := range vs {
		fmt.Fprintf(&b, "%s:%d: [%s] %s\n", v.Path, v.Line, v.Rule, v.Message)
	}

	return b.String()
}

func formatNotes(notes []string) string {
	var b strings.Builder
	for _, n := range notes {
		b.WriteString("note: " + n + "\n")
	}

	return b.String()
}

// withoutLock are the project errors and the rules except schema_lock, every level.
func withoutLock() []Rule {
	var out []Rule
	for _, r := range append(ProjectErrors(), All()...) {
		if r.Name() != "schema_lock" {
			out = append(out, r)
		}
	}

	return out
}

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func load(t *testing.T, fsys fstest.MapFS) *project.Project {
	t.Helper()
	p, err := loader.Load(fsys, loader.Options{})
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func TestOnClusterOnlyInClusterTopology(t *testing.T) {
	p := load(t, fstest.MapFS{"m/schema/01_table/t.sql": file("CREATE TABLE IF NOT EXISTS t (id UInt8) ENGINE = Memory")})
	c := &Context{Project: p}
	if got := Run(c, withoutLock()); len(got) != 0 {
		t.Fatalf("single topology: %v", got)
	}
	c.Cluster = true
	if got := Run(c, withoutLock()); len(got) != 1 || got[0].Rule != "on_cluster" {
		t.Fatalf("cluster topology: %v", got)
	}
}

// In replicated topology on_cluster reports every statement with ON CLUSTER, an exempt
// one too (a Replicated database refuses it), and none without.
func TestOnClusterReplicated(t *testing.T) {
	p := load(t, fstest.MapFS{
		"m/schema/t.sql": file("CREATE TABLE IF NOT EXISTS t (id UInt8) ENGINE = Memory"),
		"m/schema/r.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS r ON CLUSTER c REFRESH EVERY 1 HOUR " +
			"APPEND TO t AS SELECT 1 AS id"),
		"m/migrations/20260101000000_x.sql": file("ALTER TABLE t ON CLUSTER c ADD COLUMN IF NOT EXISTS a UInt8"),
	})
	c := &Context{
		Project: p, Cluster: true, Replicated: true,
	}
	got := Run(c, withoutLock())
	if len(got) != 2 || got[0].Rule != "on_cluster" || got[1].Rule != "on_cluster" ||
		!strings.Contains(got[0].Message, "a Replicated database refuses it") {
		t.Fatalf("replicated topology: %v", got)
	}
}

// Exemptions come from objects in module.yaml, by name or pattern; a refreshable view is
// allowed on_cluster by default.
func TestObjectExemption(t *testing.T) {
	fsys := fstest.MapFS{
		"m/schema/t.sql": file("CREATE TABLE t (id UInt8) ENGINE = Memory"),
		"m/schema/r.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR TO t AS SELECT 1 AS id"),
		"m/module.yaml": file("objects:\n  t:\n    allow: {on_cluster: a test table, idempotent_ddl: created once}\n" +
			"  r*:\n    allow: {on_cluster: refreshed on one replica}\n"),
	}
	c := &Context{Project: load(t, fsys), Cluster: true}
	if got := Run(c, withoutLock()); len(got) != 0 {
		t.Fatalf("exempt objects reported: %v", got)
	}
	if notes := strings.Join(c.Notes(), " "); !strings.Contains(notes, "t allows idempotent_ddl (created once)") {
		t.Errorf("the exceptions are not noted: %s", notes)
	}
	delete(fsys, "m/module.yaml")
	if got := Run(&Context{Project: load(t, fsys), Cluster: true}, withoutLock()); len(got) != 2 {
		t.Fatalf("without objects: %v", got)
	}
}

func TestSelection(t *testing.T) {
	p := load(t, fstest.MapFS{
		"a/migrations/20260101000000_x.sql": file("SELECT '${A}'"),
		"b/migrations/20260101000000_y.sql": file("SELECT '${B}'"),
		"c/migrations/20260101000001_z.sql": file("SELECT '${C}'"),
	})
	c := &Context{Project: p, Selected: map[string]bool{"a": true}}
	vs := Run(c, withoutLock())
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, v.Rule+" "+v.Path)
	}
	want := []string{
		"unique_versions a/migrations/20260101000000_x.sql",
		"variables a/migrations/20260101000000_x.sql",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestMigrationOrder(t *testing.T) {
	base := load(t, fstest.MapFS{
		"a/migrations/20260102000000_x.sql": file("SELECT 1"),
		"b/migrations/20260101000000_y.sql": file("SELECT 1"),
	})
	head := load(t, fstest.MapFS{
		"a/migrations/20260102000000_x.sql":   file("SELECT 1"),
		"a/migrations/20260101000000_old.sql": file("SELECT 1"), // added, older than base latest
		"a/migrations/20260103000000_new.sql": file("SELECT 1"), // added, newer
		"b/migrations/20260101000000_y.sql":   file("SELECT 1"),
		"new/migrations/20250101000000_n.sql": file("SELECT 1"), // module not at base
	})

	c := &Context{Project: head}
	if got := Run(c, []Rule{migrationOrder{}}); len(got) != 0 {
		t.Fatalf("without base: %v", got)
	}
	c.Base = base
	got := Run(c, []Rule{migrationOrder{}})
	if len(got) != 1 || got[0].Path != "a/migrations/20260101000000_old.sql" ||
		!strings.Contains(got[0].Message, "rename the file to a version above 20260102000000") {
		t.Fatalf("got %v", got)
	}
}

// TestMigrationAliases: an alias of two words or none, one written twice in a file and
// one shared by migrations of two modules are violations; several distinct aliases of
// one migration (a squash) are not.
func TestMigrationAliases(t *testing.T) {
	p := load(t, fstest.MapFS{
		"a/migrations/20260101000000_x.sql": file("-- +modhouse alias V1\nSELECT 1"),
		"a/migrations/20260101000001_y.sql": file("-- +modhouse alias V2\n-- +modhouse alias V3\n-- +modhouse alias V2\nSELECT 1"),
		"a/migrations/20260101000002_z.sql": file("-- +modhouse alias two words\nSELECT 1"),
		"a/migrations/20260101000003_e.sql": file("-- +modhouse alias\nSELECT 1"),
		"b/migrations/20260101000004_w.sql": file("  -- +modhouse alias V1\nSELECT 1"),
		"b/migrations/20260101000005_v.sql": file("-- +modhouse aliases V9\nSELECT 1 -- +modhouse alias V8"),
	})
	vs := Run(&Context{Project: p}, []Rule{migrationAliases{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, v.Path+": "+v.Message)
	}
	want := []string{
		"a/migrations/20260101000000_x.sql: alias V1 is also used by b/migrations/20260101000004_w.sql",
		"a/migrations/20260101000001_y.sql: alias V2 is written twice",
		"a/migrations/20260101000002_z.sql: alias \"two words\": expected one word, -- +modhouse alias <name>",
		"a/migrations/20260101000003_e.sql: alias \"\": expected one word, -- +modhouse alias <name>",
		"b/migrations/20260101000004_w.sql: alias V1 is also used by a/migrations/20260101000000_x.sql",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// TestAlterOfTemplatedObject: a placeholder schema refresh cannot put back by position,
// in an object the new migrations change, is refused: in a CREATE … AS, or neither in a
// string literal nor the value of a setting. An ALTER of an object with a placeholder in
// its definition, renamed, recreated, without a placeholder (or with the database
// variable only), or untouched since the base is not.
func TestAlterOfTemplatedObject(t *testing.T) {
	k := func(name string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + " (x UInt8) ENGINE = Kafka SETTINGS kafka_broker_list = '${B}'"
	}
	base := fstest.MapFS{
		"a/schema/k.sql":                    file(k("k")),
		"a/schema/q.sql":                    file(k("q")),
		"a/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (x UInt8) ENGINE = Memory"),
		"a/schema/d.sql":                    file("CREATE TABLE IF NOT EXISTS d (x UInt8) ENGINE = Merge(${DB}, '^t$')"),
		"a/migrations/20260101000000_x.sql": file("ALTER TABLE q MODIFY SETTING kafka_max_block_size = 1"),
	}
	head := maps.Clone(base)
	head["a/migrations/20260102000000_y.sql"] = file("ALTER TABLE k ADD COLUMN y UInt8;\n" +
		"ALTER TABLE t MODIFY SETTING s = ${S};\n" +
		"ALTER TABLE d ADD COLUMN y UInt8;\n" +
		k("r_tmp") + ";\nRENAME TABLE r_tmp TO r;\n" +
		"CREATE TABLE c AS t ENGINE = Kafka SETTINGS kafka_broker_list = '${B}';\n" +
		"ALTER TABLE t MODIFY TTL now() + INTERVAL ${DAYS} DAY")
	c := &Context{Project: load(t, head), Base: load(t, base), DatabaseVar: "DB"}
	vs := Run(c, []Rule{alterOfTemplatedObject{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", v.Path, v.Line, strings.Fields(v.Message)[0]))
	}
	// k (ALTER without a placeholder) and t (a setting) are put back by position;
	// CREATE … AS and a placeholder outside a literal (INTERVAL ${DAYS} DAY) are not.
	want := []string{"a/migrations/20260102000000_y.sql:6 c", "a/migrations/20260102000000_y.sql:7 t"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// TestPlaceholderPlace: in a module with schema files, a placeholder of a CREATE or an
// ALTER stands in a place schema refresh writes back (sqlfile.Places), in the schema
// files and in both sections of the migrations; the database variable stands anywhere;
// data statements and a module of migrations only are not checked.
func TestPlaceholderPlace(t *testing.T) {
	fs := fstest.MapFS{
		"a/schema/t.sql": file("CREATE TABLE IF NOT EXISTS t (x String DEFAULT '${A}') ENGINE = MergeTree ORDER BY x " +
			"SETTINGS s = ${S}"),
		"a/schema/v.sql": file("CREATE VIEW IF NOT EXISTS v AS SELECT x FROM ${DB}.t WHERE x = '${DB}'"),
		"a/migrations/20260101000000_x.sql": file("-- +modhouse up\nALTER TABLE t MODIFY SETTING s = ${S};\n" +
			"INSERT INTO t VALUES ('${A}');\n-- +modhouse down\nALTER TABLE t MODIFY COMMENT '${C}';"),
		"b/migrations/20260101000000_y.sql": file("CREATE TABLE IF NOT EXISTS u (x String DEFAULT '${A}') " +
			"ENGINE = Memory"),
	}
	vs := Run(&Context{Project: load(t, fs), DatabaseVar: "DB"}, []Rule{placeholderPlace{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", v.Path, v.Line, strings.Fields(v.Message)[0]))
	}
	want := []string{"a/migrations/20260101000000_x.sql:5 ${C}", "a/schema/t.sql:1 ${A}"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestBuiltinNamesUnique(t *testing.T) {
	seen := make(map[string]bool)
	for _, r := range append(ProjectErrors(), All()...) {
		if seen[r.Name()] {
			t.Fatalf("duplicate rule %s", r.Name())
		}
		seen[r.Name()] = true
	}
	if len(seen) != 44 {
		t.Fatalf("got %d rules", len(seen))
	}
	for name := range defaultLevels {
		if !seen[name] && name != project.RuleModuleDependencies {
			t.Errorf("default level of an unknown rule %s", name)
		}
	}
}

// A violation has the level of its rule: always error for a project error, the level
// of the project, else the default; a warning says so when printed.
func TestLevels(t *testing.T) {
	p := load(t, fstest.MapFS{
		"m/migrations/20260101000000_x.sql": file("SELECT '${A}'"),
		"m/schema/t.sql":                    file("CREATE TABLE t (id UInt8) ENGINE = Memory"),
	})
	c := &Context{Project: p, Levels: map[string]Level{"idempotent_ddl": LevelWarning}}
	got := map[string]Level{}
	for _, v := range Run(c, withoutLock()) {
		got[v.Rule] = v.Level
		if v.Rule == "idempotent_ddl" && !strings.Contains(v.String(), ": warning: ") {
			t.Errorf("printed %q", v)
		}
	}
	want := map[string]Level{"variables": LevelError, "idempotent_ddl": LevelWarning}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestUnclosed: a quote, a quoted identifier, a heredoc or a block comment cut by the
// end of the file is a project error; closed ones, nested comments and a line comment
// at the end are not.
func TestUnclosed(t *testing.T) {
	p := load(t, fstest.MapFS{
		"m/migrations/20260101000000_q.sql":  file("SELECT 1;\nSELECT 'it''s"),
		"m/migrations/20260101000001_i.sql":  file("SELECT `x"),
		"m/migrations/20260101000002_h.sql":  file("SELECT $a$x$"),
		"m/migrations/20260101000003_c.sql":  file("SELECT 1 /* a /* b */"),
		"m/migrations/20260101000004_ok.sql": file("SELECT 'a\\'' , `b`, $a$x$a$, \"c\" /* a /* b */ */ -- end"),
	})
	vs := Run(&Context{Project: p}, []Rule{unclosedQuoteOrComment{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", path.Base(v.Path), v.Line, v.Message))
	}
	want := []string{
		"20260101000000_q.sql:2 unclosed quote: 'it''s runs to the end of the file",
		"20260101000001_i.sql:1 unclosed quote: `x runs to the end of the file",
		"20260101000002_h.sql:1 unclosed quote: $a$x$ runs to the end of the file",
		"20260101000003_c.sql:1 unclosed comment: /* a /* b */ runs to the end of the file",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

// TestRenameOfViewSource: a new migration that renames a table materialized views fire
// on (by the lock at the base ref or now) is refused, in a list of pairs too; a rename of
// another table, an EXCHANGE, a CREATE OR REPLACE and a migration of the base are not.
func TestRenameOfViewSource(t *testing.T) {
	lock := "version: 6\nobjects:\n" +
		"  s: {kind: table, file: s.sql, ddl: x}\n" +
		"  t: {kind: table, file: t.sql, ddl: x}\n" +
		"  mv: {kind: mv, file: mv.sql, after: {s: fires_on, t: to}, ddl: x}\n"
	base := fstest.MapFS{
		"a/schema/s.sql":                    file("CREATE TABLE IF NOT EXISTS s (x UInt8) ENGINE = Memory"),
		"a/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (x UInt8) ENGINE = Memory"),
		"a/schema/mv.sql":                   file("CREATE MATERIALIZED VIEW IF NOT EXISTS mv TO t AS SELECT x FROM s"),
		"a/schema.lock":                     file(lock),
		"a/migrations/20260101000000_x.sql": file("RENAME TABLE s TO s0;\nRENAME TABLE s0 TO s"),
		"b/module.yaml":                     file("depends_on: [a]\n"),
		"b/schema/u.sql":                    file("CREATE TABLE IF NOT EXISTS u (x UInt8) ENGINE = Memory"),
		"b/schema/mv_u.sql":                 file("CREATE MATERIALIZED VIEW IF NOT EXISTS mv_u TO t AS SELECT x FROM u"),
	}
	head := maps.Clone(base)
	head["b/schema.lock"] = file("version: 6\nobjects:\n  u: {kind: table, file: u.sql, ddl: x}\n" +
		"  mv_u: {kind: mv, file: mv_u.sql, after: {u: fires_on, t: to}, ddl: x}\n")
	head["a/migrations/20260102000000_y.sql"] = file("RENAME TABLE t TO t_old;\n" +
		"EXCHANGE TABLES s AND s_new;\n" +
		"CREATE OR REPLACE TABLE s (x UInt8) ENGINE = Memory;\n" +
		"RENAME TABLE ${DB}.s TO s_old, t_old TO t")
	head["b/migrations/20260102000001_z.sql"] = file("RENAME TABLE u TO u_old")
	// A Down that renames a table back undoes its Up.
	head["a/migrations/20260102000002_w.sql"] = file("SELECT 1;\n-- +modhouse down\nRENAME TABLE s TO s_x")
	c := &Context{Project: load(t, head), Base: load(t, base)}
	vs := Run(c, []Rule{renameOfViewSource{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", v.Path, v.Line, strings.Fields(v.Message)[2]))
	}
	want := []string{"a/migrations/20260102000000_y.sql:4 s,", "b/migrations/20260102000001_z.sql:1 u,"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if !strings.Contains(vs[0].Message, "(mv)") || !strings.Contains(vs[0].Message, "EXCHANGE TABLES") {
		t.Errorf("the message names neither the views nor the advice: %s", vs[0].Message)
	}
}

func TestMaterializeAfterAdd(t *testing.T) {
	base := fstest.MapFS{
		"a/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (x UInt8) ENGINE = MergeTree ORDER BY x"),
		"a/schema/m.sql":                    file("CREATE TABLE IF NOT EXISTS m (x UInt8) ENGINE = Memory"),
		"a/migrations/20260101000000_x.sql": file("ALTER TABLE t ADD INDEX IF NOT EXISTS old x TYPE minmax"),
	}
	head := maps.Clone(base)
	head["a/migrations/20260102000000_y.sql"] = file("ALTER TABLE t ADD INDEX IF NOT EXISTS i x TYPE minmax,\n" +
		"    ADD PROJECTION IF NOT EXISTS p (SELECT x ORDER BY x);\n" +
		"ALTER TABLE t ADD INDEX IF NOT EXISTS j x TYPE set(0);\n" +
		"ALTER TABLE t ADD COLUMN IF NOT EXISTS y UInt8;\n" +
		"ALTER TABLE m ADD INDEX IF NOT EXISTS k x TYPE minmax;\n" +
		"-- +goose Down\nALTER TABLE t MATERIALIZE INDEX j")
	head["a/migrations/20260103000000_z.sql"] = file("ALTER TABLE t MATERIALIZE INDEX i")
	head["a/migrations/20260104000000_n.sql"] = file("CREATE TABLE IF NOT EXISTS n (x UInt8) ENGINE = MergeTree ORDER BY x;\n" +
		"ALTER TABLE n ADD INDEX IF NOT EXISTS ni x TYPE minmax")
	head["a/module.yaml"] = file("objects:\n  m: {allow: {materialize_after_add: a Memory table has no parts}}\n")
	c := &Context{Project: load(t, head), Base: load(t, base)}
	vs := Run(c, []Rule{materializeAfterAdd{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", v.Path, v.Line, strings.Join(strings.Fields(v.Message)[:3], " ")))
	}
	// i is materialized by a later migration; the old index is in the base; m is exempt;
	// n is created by the new migrations (no old parts); a MATERIALIZE in Down does not
	// count.
	want := []string{
		"a/migrations/20260102000000_y.sql:2 ADD PROJECTION p",
		"a/migrations/20260102000000_y.sql:3 ADD INDEX j",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// TestSingleWriterScopes: scope all (default) reports every table of several writers,
// scope raw only a raw table written by a view over a stream and by another view.
func TestSingleWriterScopes(t *testing.T) {
	p, err := loader.Load(os.DirFS("testdata/layers/modules"), loader.Options{})
	if err != nil {
		t.Fatal(err)
	}
	run := func(scope string) []string {
		c := &Context{
			Project: p, StreamingEngines: streaming,
			Streaming: func(engine string) bool { return slices.Contains(streaming, engine) },
		}
		if scope != "" {
			c.Params = map[string]map[string]any{"single_writer": {"scope": scope}}
		}
		vs := Run(c, []Rule{singleWriter{}})
		out := make([]string, 0, len(vs))
		for _, v := range vs {
			out = append(out, path.Base(v.Path))
		}

		return out
	}
	if got := run(""); !reflect.DeepEqual(got, []string{"agg_plain.sql", "balances.sql", "raw_orders.sql"}) {
		t.Errorf("scope all: %v", got)
	}
	if got := run("raw"); !reflect.DeepEqual(got, []string{"raw_orders.sql"}) {
		t.Errorf("scope raw: %v", got)
	}
}

// TestNamingForbidden: naming refuses the marks of a leftover without patterns too;
// test_ is not one (a business table test_results), and forbidden replaces the default.
func TestNamingForbidden(t *testing.T) {
	p := load(t, fstest.MapFS{
		"m/schema/tmp_x.sql":        file("CREATE TABLE tmp_x (id UInt8) ENGINE = Memory"),
		"m/schema/orders_old.sql":   file("CREATE TABLE orders_old (id UInt8) ENGINE = Memory"),
		"m/schema/test_results.sql": file("CREATE TABLE test_results (id UInt8) ENGINE = Memory"),
	})
	names := func(c *Context) []string {
		vs := Run(c, []Rule{naming{}})
		out := make([]string, 0, len(vs))
		for _, v := range vs {
			out = append(out, path.Base(v.Path))
		}

		return out
	}
	if got := names(&Context{Project: p}); !reflect.DeepEqual(got, []string{"orders_old.sql", "tmp_x.sql"}) {
		t.Errorf("default: %v", got)
	}
	c := &Context{Project: p, Params: map[string]map[string]any{"naming": {"forbidden": []any{"test_*"}}}}
	if got := names(c); !reflect.DeepEqual(got, []string{"test_results.sql"}) {
		t.Errorf("forbidden: %v", got)
	}
}

// TestStreamErrors: a stream handles bad messages by its error mode, not by a number of
// broken messages to skip; in mode stream each of its views reads _error.
func TestStreamErrors(t *testing.T) {
	kafka := func(settings string) string {
		return `"CREATE TABLE %s (` + "`id`" + ` UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = 'k:9092'` +
			settings + `"`
	}
	lock := "version: 6\nobjects:\n" +
		"  k_none: {kind: table, file: k_none.sql, ddl: " + fmt.Sprintf(kafka(""), "k_none") + "}\n" +
		"  k_zero: {kind: table, file: k_zero.sql, ddl: " +
		fmt.Sprintf(kafka(", kafka_skip_broken_messages = 0"), "k_zero") + "}\n" +
		"  k_skip: {kind: table, file: k_skip.sql, ddl: " +
		fmt.Sprintf(kafka(", kafka_skip_broken_messages = 10"), "k_skip") + "}\n" +
		"  k_mode: {kind: table, file: k_mode.sql, ddl: " +
		fmt.Sprintf(kafka(", kafka_handle_error_mode = 'stream'"), "k_mode") + "}\n"
	// Of the views of k_mode, mv_ok reads _error, mv_bad does not.
	lock += "  mv_ok: {kind: mv, file: mv_ok.sql, after: {k_mode: fires_on, t: to}, ddl: \"CREATE MATERIALIZED " +
		"VIEW mv_ok TO t (`id` UInt64) AS SELECT id FROM k_mode WHERE _error = ''\"}\n" +
		"  mv_bad: {kind: mv, file: mv_bad.sql, after: {k_mode: fires_on, t: to}, ddl: \"CREATE MATERIALIZED " +
		"VIEW mv_bad TO t (`id` UInt64) AS SELECT id FROM k_mode\"}\n" +
		"  t: {kind: table, file: t.sql, ddl: \"CREATE TABLE t (`id` UInt64) ENGINE = Memory\"}\n"
	fsys := fstest.MapFS{"m/schema.lock": file(lock)}
	for _, n := range []string{"mv_ok", "mv_bad"} {
		fsys["m/schema/"+n+".sql"] = file("CREATE MATERIALIZED VIEW " + n + " TO t AS SELECT id FROM k_mode")
	}
	fsys["m/schema/t.sql"] = file("CREATE TABLE t (id UInt64) ENGINE = Memory")
	for _, n := range []string{"k_none", "k_zero", "k_skip", "k_mode"} {
		fsys["m/schema/"+n+".sql"] = file("CREATE TABLE " + n + " (id UInt64) ENGINE = Kafka")
	}
	c := &Context{
		Project: load(t, fsys), StreamingEngines: streaming,
		Streaming: func(engine string) bool { return slices.Contains(streaming, engine) },
	}
	vs := Run(c, []Rule{streamErrors{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, path.Base(v.Path))
	}
	if want := []string{"k_mode.sql", "k_none.sql", "k_skip.sql", "k_zero.sql"}; !reflect.DeepEqual(got, want) ||
		!strings.Contains(vs[0].Message, "view(s) mv_bad do not read _error") ||
		!strings.Contains(vs[2].Message, "up to 10 messages of a block it cannot parse are dropped") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestAllow: an exception on the line before a statement of a migration drops the
// violations of its rules on that statement, not on the next one nor of other rules; a
// project error cannot be allowed; a malformed, misplaced or unknown exception is a
// project error (section_markers).
func TestAllow(t *testing.T) {
	p := load(t, fstest.MapFS{
		"m/migrations/20260101000000_x.sql": file("-- +modhouse allow idempotent_ddl: created once by hand\n" +
			"CREATE TABLE a (id UInt8)\n  ENGINE = Memory;\n" +
			"CREATE TABLE b (id UInt8) ENGINE = Memory;\n" +
			"-- +modhouse allow non_idempotent_statement, idempotent_ddl: a one-off fill\n" +
			"INSERT INTO b SELECT '${UNDEFINED}';\n" +
			"-- +modhouse allow variables: no\nSELECT 1;\n" +
			"-- +modhouse allow on_clustr: typo\nSELECT 2;\n" +
			"-- +modhouse allow idempotent_ddl\nSELECT 3;\n" +
			"-- +modhouse allow idempotent_ddl:\nSELECT 4;\n" +
			"-- +modhouse allow idempotent_ddl: at the end\n"),
		"m/schema/c.sql": file("-- +modhouse allow idempotent_ddl: in a schema file\n" +
			"CREATE TABLE IF NOT EXISTS c (id UInt8) ENGINE = Memory"),
	})
	vs := Run(&Context{Project: p}, withoutLock())
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", path.Base(v.Path), v.Line, v.Rule))
	}
	want := []string{
		"20260101000000_x.sql:4 idempotent_ddl",
		"20260101000000_x.sql:6 variables",
		"20260101000000_x.sql:7 section_markers",
		"20260101000000_x.sql:9 section_markers",
		"20260101000000_x.sql:11 section_markers",
		"20260101000000_x.sql:13 section_markers",
		"20260101000000_x.sql:15 section_markers",
		"c.sql:1 section_markers",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// TestOwnership: module_visibility refuses a dependency on a module that exposes nothing
// and an exposed name the module does not declare;
// no_foreign_writes refuses a statement that changes an object of another module (of
// its schema files or created by its migrations, unqualified or in the database
// variable), not one of another database nor its own.
func TestOwnership(t *testing.T) {
	p := load(t, fstest.MapFS{
		"core/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (id UInt8) ENGINE = Memory"),
		"core/migrations/20260101000000_x.sql": file("CREATE TABLE IF NOT EXISTS tmp (id UInt8) ENGINE = Memory"),
		"priv/module.yaml":                     file("exposes: []\n"),
		"core/module.yaml":                     file("exposes: [t, tmp, nope]\n"),
		"priv/migrations/20260101000001_y.sql": file("SELECT 1"),
		"open/migrations/20260101000003_o.sql": file("SELECT 1"), // no exposes: everything exposed
		"rep/module.yaml":                      file("depends_on: [core, priv, open]\n"),
		"rep/schema/r.sql":                     file("CREATE TABLE IF NOT EXISTS r (id UInt8) ENGINE = Memory"),
		"rep/migrations/20260101000002_z.sql": file("ALTER TABLE t ADD COLUMN IF NOT EXISTS a UInt8;\n" +
			"INSERT INTO ${DB}.t SELECT 1;\nINSERT INTO other.t SELECT 1;\nINSERT INTO r SELECT 1;\n" +
			"DROP TABLE IF EXISTS tmp;\nRENAME TABLE r TO r2, t TO t2;\n" +
			"-- +modhouse allow no_foreign_writes: agreed with core\nTRUNCATE TABLE t"),
	})
	c := &Context{Project: p, DatabaseVar: "DB"}
	vs := Run(c, []Rule{moduleVisibility{}, noForeignWrites{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s %s", path.Base(v.Path), v.Line, v.Rule, strings.Fields(v.Message)[2]))
	}
	want := []string{
		"module.yaml:0 module_visibility nope,",
		"20260101000002_z.sql:1 no_foreign_writes t",
		"20260101000002_z.sql:2 no_foreign_writes t",
		"20260101000002_z.sql:5 no_foreign_writes tmp",
		"20260101000002_z.sql:6 no_foreign_writes t",
		"module.yaml:0 module_visibility on",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if m := vs[len(vs)-1].Message; !strings.HasPrefix(m, "rep depends on priv,") {
		t.Fatalf("the module that exposes nothing: %s", m)
	}
}

// TestNoForeignWritesPause: a DETACH of a view over a stream of another module and its
// ATTACH later in the same section are a pause, no change; a pause of a view over a
// plain table, an ATTACH before the DETACH and a pair split by the sections are changes,
// and those of a view over a stream say how to pause it.
func TestNoForeignWritesPause(t *testing.T) {
	p := load(t, fstest.MapFS{
		"shop/schema/events.sql":    file("CREATE TABLE IF NOT EXISTS events (s String) ENGINE = Kafka"),
		"shop/schema/raw.sql":       file("CREATE TABLE IF NOT EXISTS raw (s String) ENGINE = Memory"),
		"shop/schema/orders.sql":    file("CREATE TABLE IF NOT EXISTS orders (s String) ENGINE = Memory"),
		"shop/schema/mv_raw.sql":    file("CREATE MATERIALIZED VIEW IF NOT EXISTS mv_raw TO raw AS SELECT s FROM events"),
		"shop/schema/mv_orders.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS mv_orders TO orders AS SELECT s FROM raw"),
		"shop/schema.lock": file("version: 6\nobjects:\n" +
			"  events: {kind: table, file: events.sql, class: passive, ddl: 'CREATE TABLE events (s String) ENGINE = Kafka'}\n" +
			"  raw: {kind: table, file: raw.sql, class: passive, ddl: 'CREATE TABLE raw (s String) ENGINE = Memory'}\n" +
			"  orders: {kind: table, file: orders.sql, class: passive, ddl: 'CREATE TABLE orders (s String) ENGINE = Memory'}\n" +
			"  mv_raw: {kind: mv, file: mv_raw.sql, class: initiator, after: {events: fires_on, raw: to}, ddl: x}\n" +
			"  mv_orders: {kind: mv, file: mv_orders.sql, class: trigger, after: {raw: fires_on, orders: to}, ddl: x}\n"),
		"rep/module.yaml": file("depends_on: [shop]\n"),
		"rep/migrations/20260101000000_x.sql": file("-- +modhouse up\n" +
			"DETACH TABLE IF EXISTS mv_raw;\nSELECT 1;\nATTACH TABLE IF NOT EXISTS mv_raw;\n" +
			"DETACH TABLE IF EXISTS mv_orders;\nATTACH TABLE IF NOT EXISTS mv_orders;\n" +
			"ATTACH TABLE IF NOT EXISTS mv_raw;\nDETACH TABLE IF EXISTS mv_raw;\n" +
			"-- +modhouse down\nATTACH TABLE IF NOT EXISTS mv_raw;"),
	})
	c := &Context{
		Project: p, StreamingEngines: streaming,
		Streaming: func(engine string) bool { return slices.Contains(streaming, engine) },
	}
	vs := Run(c, []Rule{noForeignWrites{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%d %s %t", v.Line, strings.Fields(v.Message)[2],
			strings.Contains(v.Message, "attach it back in the same section")))
	}
	want := []string{
		"5 mv_orders false", "6 mv_orders false",
		"7 mv_raw true", "8 mv_raw true", "10 mv_raw true",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// TestDestructiveChange: the Up sections of the migrations added since the base that
// destroy data need an exception; a DROP of a view (also written DROP TABLE) does not.
func TestDestructiveChange(t *testing.T) {
	base := fstest.MapFS{
		"m/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (id UInt8, a UInt8) ENGINE = Memory"),
		"m/schema/mv.sql":                   file("CREATE MATERIALIZED VIEW IF NOT EXISTS mv TO t AS SELECT 1 AS id"),
		"m/migrations/20260101000000_x.sql": file("DROP TABLE IF EXISTS old"),
	}
	head := maps.Clone(base)
	head["m/migrations/20260102000000_y.sql"] = file("DROP TABLE IF EXISTS t;\nDROP VIEW IF EXISTS v;\n" +
		"DROP TABLE IF EXISTS mv;\nALTER TABLE t DROP COLUMN IF EXISTS a, ADD COLUMN IF NOT EXISTS b UInt8;\n" +
		"TRUNCATE TABLE t;\nCREATE OR REPLACE TABLE t (id UInt8) ENGINE = Memory;\n" +
		"REPLACE TABLE t (id UInt8) ENGINE = Memory;\n" +
		"-- +modhouse allow destructive_change: the table is empty\nDROP TABLE IF EXISTS u;\n" +
		"DROP TABLE IF EXISTS mv, w SYNC;\n" +
		"-- +modhouse down\nDROP TABLE IF EXISTS t2")
	c := &Context{Project: load(t, head), Base: load(t, base)}
	vs := Run(c, []Rule{destructiveChange{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%d %s", v.Line, strings.Join(strings.Fields(v.Message)[:3], " ")))
	}
	want := []string{
		"1 DROP TABLE t", "4 DROP COLUMN a", "5 TRUNCATE t deletes", "6 CREATE OR REPLACE", "7 REPLACE TABLE t",
		"10 DROP TABLE w",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// TestSchemaLockCurrent: a migration newer than the one schema.lock records is reported;
// a lock without one includes no migration; a module without a lock is left to
// schema_lock.
func TestSchemaLockCurrent(t *testing.T) {
	lock := func(migration string) *fstest.MapFile {
		return file("version: 6\n" + migration + "objects:\n  t: {kind: table, file: t.sql, ddl: x}\n")
	}
	p := load(t, fstest.MapFS{
		"a/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (id UInt8) ENGINE = Memory"),
		"a/schema.lock":                     lock("migration: 20260102000000\n"),
		"a/migrations/20260101000000_x.sql": file("SELECT 1"),
		"a/migrations/20260102000000_y.sql": file("SELECT 1"),
		"a/migrations/20260103000000_z.sql": file("SELECT 1"),
		"b/schema/u.sql":                    file("CREATE TABLE IF NOT EXISTS u (id UInt8) ENGINE = Memory"),
		"b/schema.lock":                     file("version: 6\nobjects:\n  u: {kind: table, file: u.sql, ddl: x}\n"),
		"b/migrations/20260101000000_x.sql": file("SELECT 1"),
		"c/migrations/20260101000000_x.sql": file("SELECT 1"),
	})
	vs := Run(&Context{Project: p}, []Rule{schemaLockCurrent{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, v.Path)
	}
	want := []string{"a/migrations/20260103000000_z.sql", "b/migrations/20260101000000_x.sql"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

// A name prefix or a folder that says another layer than the object gets, and a layer
// folder inside another, are violations of layer_order; a hint that agrees is none.
func TestLayerHints(t *testing.T) {
	ddl := func(name string) string { return "CREATE TABLE " + name + " (a UInt8) ENGINE = Memory" }
	fsys := fstest.MapFS{
		"core/schema/mart/raw_x.sql":  file(ddl("raw_x")),
		"core/schema/raw_y.sql":       file(ddl("raw_y")),
		"core/schema/mart/mv_t.sql":   file("CREATE MATERIALIZED VIEW mv_t TO raw_y AS SELECT a FROM raw_x"),
		"core/schema/core/mart/v.sql": file("CREATE VIEW v AS SELECT a FROM raw_y"),
		"core/schema/core/fine.sql":   file(ddl("fine")),
		"core/schema/raw/mv_fine.sql": file("CREATE MATERIALIZED VIEW mv_fine TO raw_y AS SELECT a FROM raw_x"),
		"core/schema.lock": file(`version: 6
objects:
  raw_x: {kind: table, file: mart/raw_x.sql, ddl: "CREATE TABLE raw_x (a UInt8) ENGINE = Memory"}
  raw_y: {kind: table, file: raw_y.sql, ddl: "CREATE TABLE raw_y (a UInt8) ENGINE = Memory"}
  mv_t: {kind: mv, file: mart/mv_t.sql, after: {raw_x: fires_on, raw_y: to}, ddl: "CREATE MATERIALIZED VIEW mv_t TO raw_y (a UInt8) AS SELECT a FROM raw_x"}
  mv_fine: {kind: mv, file: raw/mv_fine.sql, after: {raw_x: fires_on, raw_y: to}, ddl: "CREATE MATERIALIZED VIEW mv_fine TO raw_y (a UInt8) AS SELECT a FROM raw_x"}
  v: {kind: view, file: core/mart/v.sql, after: {raw_y: ref}, ddl: "CREATE VIEW v (a UInt8) AS SELECT a FROM raw_y"}
  fine: {kind: table, file: core/fine.sql, ddl: "CREATE TABLE fine (a UInt8) ENGINE = Memory"}
`),
	}
	c := &Context{Project: load(t, fsys), Layers: project.Layers{
		Order: []string{project.LayerSource, "raw", "core", "mart"}, Prefixes: map[string][]string{"raw": {"raw_"}},
	}}
	vs := Run(c, []Rule{layerOrder{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, v.Path+": "+v.Message)
	}
	want := []string{
		"core/schema/core/mart/v.sql: view v is in the folders of layers core and mart: a layer folder inside another",
		"core/schema/mart/mv_t.sql: mv mv_t: its folder says layer mart, the object is of layer raw, the layer of " +
			"its target raw_y",
		"core/schema/mart/raw_x.sql: table raw_x: its folder says layer mart, the object is of layer raw, by its " +
			"name prefix",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// Every entry of objects matches an object, allows rules with a level for a reason, and
// places its objects as the topology can, the same way for every entry of an object.
func TestModuleObjects(t *testing.T) {
	fsys := fstest.MapFS{
		"m/schema/t.sql":     file("CREATE TABLE IF NOT EXISTS t (a UInt8) ENGINE = Memory"),
		"m/schema/rmv_a.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS rmv_a REFRESH EVERY 1 HOUR TO t AS SELECT 1 AS a"),
		"m/module.yaml": file(`objects:
  t*: {allow: {naming: legacy names}}
  t: {allow: {no_such_rule: x, no_set: y, naming: "  ", single_writer: a union}, replicas: two}
  rmv_*: {replicas: one_per_shard}
  rmv_a: {replicas: one}
`),
	}
	messages := func(c *Context) []string {
		vs := Run(c, []Rule{moduleObjects{}})
		out := make([]string, 0, len(vs))
		for _, v := range vs {
			out = append(out, v.Message)
		}

		return out
	}
	want := []string{
		"objects: rmv_a is placed one_per_shard and one by different entries",
		`objects: t: allow: naming needs a reason: {naming: <why the rule does not apply>}`,
		`objects: t: allow: unknown rule "no_such_rule"`,
		"objects: t: no_set is a project error, it cannot be allowed",
		`objects: t: replicas must be all, one or one_per_shard, got "two"`,
	}
	c := &Context{Project: load(t, fsys)}
	if got := messages(c); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if notes := strings.Join(c.Notes(), " "); !strings.Contains(notes, "module m: t allows single_writer (a union); "+
		"t* allows naming (legacy names)") {
		t.Errorf("notes: %s", notes)
	}
	c = &Context{Project: load(t, fsys), Replicated: true}
	if got := messages(c); !slices.ContainsFunc(got, func(m string) bool {
		return strings.Contains(m, "replicas one_per_shard in replicated mode")
	}) {
		t.Errorf("replicated: %q", got)
	}
}

// module_visibility: an entry of objects matches an object of its module (of a schema
// file or created by a migration, not yet in schema/), an opaque one no object of
// another module; a stale entry fails lint, never a deploy (not a project error).
func TestObjectEntriesVisibility(t *testing.T) {
	fsys := fstest.MapFS{
		"a/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (x UInt8) ENGINE = Memory"),
		"a/migrations/20260101000000_v.sql": file("CREATE VIEW IF NOT EXISTS v_new AS SELECT 1"),
		"a/module.yaml": file("objects:\n  gone: {allow: {naming: renamed since}}\n  v_new: {opaque: true}\n" +
			"  v_*: {opaque: true}\n  \"*\": {allow: {naming: legacy names}}\n"),
		"b/schema/v_b.sql": file("CREATE VIEW IF NOT EXISTS v_b AS SELECT 1"),
	}
	vs := Run(&Context{Project: load(t, fsys)}, []Rule{moduleVisibility{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, v.Message)
	}
	want := []string{
		"objects: gone matches no object of module a",
		"objects: v_* declares opaque v_b of module b too",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if IsProjectError("module_visibility") {
		t.Fatal("a stale entry must not stop a deploy")
	}
}
