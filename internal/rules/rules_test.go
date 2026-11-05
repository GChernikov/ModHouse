package rules

import (
	"flag"
	"fmt"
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
// (cluster topology, default phases, vars KAFKA_BROKERS) and compares the violations
// with testdata/<case>/want.txt.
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
				Project: p,
				Phases:  project.DefaultPhases(),
				Cluster: true,
				Vars:    envsub.MapLookup(map[string]string{"KAFKA_BROKERS": "kafka:9092"}),
			}
			got := format(Run(c, Builtin()))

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
	c := &Context{Project: p, Phases: project.DefaultPhases()}
	if got := Run(c, Builtin()); len(got) != 0 {
		t.Fatalf("single topology: %v", got)
	}
	c.Cluster = true
	if got := Run(c, Builtin()); len(got) != 1 || got[0].Rule != "on_cluster" {
		t.Fatalf("cluster topology: %v", got)
	}
}

func TestPhaseExemption(t *testing.T) {
	p := load(t, fstest.MapFS{"m/schema/01_raw/t.sql": file("CREATE TABLE t (id UInt8) ENGINE = Memory")})
	c := &Context{
		Project: p,
		Phases:  []project.Phase{{Name: "raw", Exempt: []string{"on_cluster", "idempotent_ddl"}}},
		Cluster: true,
	}
	if got := Run(c, Builtin()); len(got) != 0 {
		t.Fatalf("exempt phase reported: %v", got)
	}
}

func TestSelection(t *testing.T) {
	p := load(t, fstest.MapFS{
		"a/migrations/20260101000000_x.sql": file("SELECT '${A}'"),
		"b/migrations/20260101000000_y.sql": file("SELECT '${B}'"),
		"c/migrations/20260101000001_z.sql": file("SELECT '${C}'"),
	})
	c := &Context{Project: p, Phases: project.DefaultPhases(), Selected: map[string]bool{"a": true}}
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

	c := &Context{Project: head, Phases: project.DefaultPhases()}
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

func TestBuiltinNamesUnique(t *testing.T) {
	seen := make(map[string]bool)
	for _, r := range Builtin() {
		if seen[r.Name()] {
			t.Fatalf("duplicate rule %s", r.Name())
		}
		seen[r.Name()] = true
	}
	if len(seen) != 12 {
		t.Fatalf("got %d rules", len(seen))
	}
}
