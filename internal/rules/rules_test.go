package rules

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/project"
)

var update = flag.Bool("update", false, "rewrite testdata/*/want.txt")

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
				Project:     p,
				Policies:    project.DefaultPolicies(),
				Cluster:     true,
				Vars:        envsub.MapLookup(map[string]string{"KAFKA_BROKERS": "kafka:9092"}),
				StateTables: []string{"modhouse_versions", "modhouse_repeatables", "modhouse_lock"},
			}
			if name == "naming" {
				c.Naming = map[string]string{"view": "v_*", "mv": "mv_*", "rmv": "rmv_*"}
			}
			rules := Builtin()
			if name != "schema_lock" {
				rules = withoutLock()
			}
			got := format(Run(c, rules))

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

// withoutLock are the built-in rules except schema_lock.
func withoutLock() []Rule {
	var out []Rule
	for _, r := range Builtin() {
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
	c := &Context{Project: p, Policies: project.DefaultPolicies()}
	if got := Run(c, withoutLock()); len(got) != 0 {
		t.Fatalf("single topology: %v", got)
	}
	c.Cluster = true
	if got := Run(c, withoutLock()); len(got) != 1 || got[0].Rule != "on_cluster" {
		t.Fatalf("cluster topology: %v", got)
	}
}

// Exemptions come from the policies matching the kind and engine of the object: from
// schema.lock when it has the object, from the source otherwise.
func TestPolicyExemption(t *testing.T) {
	p := load(t, fstest.MapFS{
		"m/schema/t.sql": file("CREATE TABLE t (id UInt8) ENGINE = Memory"),
		"m/schema/r.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR TO t AS SELECT 1 AS id"),
	})
	c := &Context{
		Project: p,
		Policies: append(project.DefaultPolicies(), project.Policy{
			Match: project.Selector{Engine: []string{"Memory"}}, Exempt: []string{"on_cluster", "idempotent_ddl"},
		}),
		Cluster: true,
	}
	if got := Run(c, withoutLock()); len(got) != 0 {
		t.Fatalf("exempt objects reported: %v", got)
	}
	c.Policies = nil
	if got := Run(c, withoutLock()); len(got) != 3 {
		t.Fatalf("without policies: %v", got)
	}
}

func TestSelection(t *testing.T) {
	p := load(t, fstest.MapFS{
		"a/migrations/20260101000000_x.sql": file("SELECT '${A}'"),
		"b/migrations/20260101000000_y.sql": file("SELECT '${B}'"),
		"c/migrations/20260101000001_z.sql": file("SELECT '${C}'"),
	})
	c := &Context{Project: p, Policies: project.DefaultPolicies(), Selected: map[string]bool{"a": true}}
	vs := Run(c, Builtin())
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

	c := &Context{Project: head, Policies: project.DefaultPolicies()}
	if got := Run(c, []Rule{migrationOrder{}}); len(got) != 0 {
		t.Fatalf("without base: %v", got)
	}
	c.Base = base
	got := Run(c, []Rule{migrationOrder{}})
	if len(got) != 1 || got[0].Path != "a/migrations/20260101000000_old.sql" ||
		!strings.Contains(got[0].Message, "modhouse migration rebase") {
		t.Fatalf("got %v", got)
	}
}

// TestAlterOfTemplatedObject: an object with a placeholder in its history that the new
// migrations ALTER, or create with CREATE … AS, is refused; renamed, recreated, without
// a placeholder (or with the database variable only), or untouched since the base it is
// not.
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
		"CREATE TABLE c AS t ENGINE = Kafka SETTINGS kafka_broker_list = '${B}'")
	c := &Context{Project: load(t, head), Base: load(t, base), Policies: project.DefaultPolicies(), DatabaseVar: "DB"}
	vs := Run(c, []Rule{alterOfTemplatedObject{}})
	got := make([]string, 0, len(vs))
	for _, v := range vs {
		got = append(got, fmt.Sprintf("%s:%d %s", v.Path, v.Line, strings.Fields(v.Message)[0]))
	}
	want := []string{"a/migrations/20260102000000_y.sql:2 t", "a/migrations/20260102000000_y.sql:6 c", "a/schema/k.sql:1 k"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}

func TestBuiltinNamesUnique(t *testing.T) {
	seen := make(map[string]bool)
	for _, r := range Builtin() {
		if seen[r.Name()] {
			t.Fatalf("duplicate rule %s", r.Name())
		}
		seen[r.Name()] = true
	}
	if len(seen) != 15 {
		t.Fatalf("got %d rules", len(seen))
	}
}
