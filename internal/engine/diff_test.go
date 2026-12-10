package engine

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/project"
)

func TestVanishedReplacement(t *testing.T) {
	const name = "_tmp_replace_4a63128a04297a6b_iaykreng454a637c"
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name, fmt.Errorf("show create: %w", &clickhouse.Exception{Code: 390}), true},
		{name, &clickhouse.Exception{Code: 60}, true},
		{name, &clickhouse.Exception{Code: 497}, false},
		{"orders", &clickhouse.Exception{Code: 390}, false},
		{"_tmp_replace_orders", &clickhouse.Exception{Code: 60}, false},
		{name, errors.New("connection lost"), false},
	} {
		if got := vanishedReplacement(tc.name, tc.err); got != tc.want {
			t.Errorf("%s: %v: got %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// TestDiffFires: a view of both databases that fires on other tables differs, in any
// order of the tables; a view of one database only is left to OnlySource / OnlyTarget.
func TestDiffFires(t *testing.T) {
	src := map[string][]string{"mv": {"orders"}, "mv2": {"b", "a"}, "gone": {"x"}}
	tgt := map[string][]string{"mv2": {"a", "b"}, "new": {"y"}, "mv3": {"t"}}
	both := func(v string) bool { return v != "gone" && v != "new" }
	got := diffFires(src, tgt, both)
	want := []FiresDiff{
		{View: "mv", Source: []string{"orders"}, Target: []string{}},
		{View: "mv3", Source: []string{}, Target: []string{"t"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// Catalog lookup retains the existing file path and recognizes newer object kinds.
func TestSchemaFileCatalog(t *testing.T) {
	p := orderRun(t, orderFS()).p
	m := p.Module("core")
	files := schemaObjects(m)
	if f := files["raw"]; f == nil || m.SchemaPath(f) != "tables/raw.sql" {
		t.Fatalf("raw file: %+v", f)
	}
	other := &File{Path: "m/schema/idx.sql", Content: []byte("CREATE INVERTED INDEX IF NOT EXISTS idx")}
	catalog := schemaObjects(&Module{Schema: []*File{other}})
	if catalog["idx"] != other {
		t.Fatalf("unmodeled object: %+v", catalog)
	}
}

// Known names are qualified, but no difference may disappear just because the
// object is not among the generated files.
func TestProofRetainsUnexpectedDifferences(t *testing.T) {
	rep := &ProofError{}
	rep.add(&DiffReport{
		Different:  []DDLDiff{{Object: "dependency"}, {Object: "known"}},
		OnlySource: []string{"missing"},
		OnlyTarget: []string{"extra"},
		Fires:      []FiresDiff{{View: "unknown_view"}},
	}, map[string]string{"known": "m/known"})
	if rep.empty() || len(rep.Diffs) != 2 || rep.Diffs[0].Object != "dependency" ||
		rep.Diffs[1].Object != "m/known" || !reflect.DeepEqual(rep.Missing, []string{"missing"}) ||
		!reflect.DeepEqual(rep.Extra, []string{"extra"}) || len(rep.Fires) != 1 || rep.Fires[0].View != "unknown_view" {
		t.Fatalf("proof discarded a difference: %+v", rep)
	}
}

// A migrations-only BASE executes its old migrations before HEAD. A forbidden
// placeholder in that history must not be silently frozen into server DDL.
func TestModeledChecksReplayedBaseMigrations(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id"
	for _, tc := range []struct {
		name, sql         string
		schema, wantError bool
	}{
		{"replayed default", "CREATE TABLE t (id UInt64 DEFAULT ${N}) ENGINE = MergeTree ORDER BY id", false, true},
		{"recorded default", "CREATE TABLE t (id UInt64 DEFAULT ${N}) ENGINE = MergeTree ORDER BY id", true, false},
		{"replayed setting", prefix + " SETTINGS parts_to_throw_insert = ${N}", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mig := &project.Migration{File: project.File{Path: "m/migrations/1_init.sql", Content: []byte(tc.sql)}, Version: 1}
			bm := &project.Module{Name: "m", Migrations: []*project.Migration{mig}}
			if tc.schema {
				bm.Schema = []*project.File{{Path: "m/schema/t.sql", Content: []byte(prefix)}}
			}
			base := &project.Project{Modules: []*project.Module{bm}}
			head := &project.Project{Modules: []*project.Module{{Name: "m", Migrations: []*project.Migration{mig}}}}
			err := (&Engine{}).checkModeled(head, base, []string{"m"}, []string{"m"})
			if (err != nil) != tc.wantError {
				t.Fatalf("got %v, want error %v", err, tc.wantError)
			}
			if tc.wantError && !strings.Contains(err.Error(), "m/migrations/1_init.sql:1:") {
				t.Fatalf("missing migration location: %v", err)
			}
		})
	}
}

func TestModeledChecksHeadSchema(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64 DEFAULT "
	const suffix = ") ENGINE = MergeTree ORDER BY id"
	p := func(value string) *Project {
		return &project.Project{Modules: []*project.Module{{Name: "m", Schema: []*project.File{
			{Path: "m/schema/t.sql", Content: []byte(prefix + value + suffix)},
		}}}}
	}
	err := (&Engine{}).checkModeled(p("${N}"), p("300"), []string{"m"}, []string{"m"})
	if err == nil || !strings.Contains(err.Error(), "m/schema/t.sql:1: ${N}") {
		t.Fatalf("expected HEAD placeholder refusal: %v", err)
	}
}

// The model, not the last statement of a migration, supplies binding identity.
func TestCatalogBindingContract(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = "
	values := Vars{"N": "300", "M": "300"}
	for _, name := range []string{"N", "M"} {
		def, err := readIndependentDefinition(prefix+"${"+name+"}", "", values, false)
		if err != nil {
			t.Fatal(err)
		}
		f := DumpFile{Content: []byte(prefix + "300")}
		lock := project.LockObject{DDL: prefix + "300"}
		if err, _ := bindObject(&f, &lock, def.bindings); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(f.Content), "${"+name+"}") || !strings.Contains(lock.DDL, "${"+name+"}") {
			t.Fatal("model binding lost")
		}
	}
	def, err := readIndependentDefinition(prefix+"${N}", "", values, false)
	if err != nil {
		t.Fatal(err)
	}
	f := DumpFile{Content: []byte("CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id")}
	lock := project.LockObject{DDL: prefix + "300"}
	if err, _ := bindObject(&f, &lock, def.bindings); err == nil {
		t.Fatal("removed binding was silently accepted")
	}
}
