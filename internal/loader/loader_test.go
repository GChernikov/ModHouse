package loader

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/project"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func TestLoadMultiModule(t *testing.T) {
	fsys := fstest.MapFS{
		"README.md":                                 file("ignored"),
		"core/module.yaml":                          file("prefix: core_\nx-owner: data\n"),
		"core/schema/02_view/core_v.sql":            file("CREATE VIEW core_v AS SELECT 1"),
		"core/schema/01_table/core_b.sql":           file("b"),
		"core/schema/01_table/core_a.sql":           file("a"),
		"core/schema/01_table/notes.txt":            file("ignored"),
		"core/schema/01_table/sub/x.sql":            file("x"),
		"core/schema/Any Dir/y.sql":                 file("y"),
		"core/schema/.hidden/h.sql":                 file("ignored"),
		"core/schema/root.sql":                      file("r"),
		"core/schema.lock":                          file("version: 6\n"),
		"reports/module.yaml":                       file("name: rep\ndepends_on: [core]\nexposes: []\n"),
		"reports/migrations/20260101000000_.sql":    file("SELECT 1"),
		"reports/migrations/20260101000001_a.b.sql": file("SELECT 2"),
		"reports/migrations/bad.sql":                file("SELECT 3"),
		"reports/migrations/README.md":              file("ignored"),
		"no_module/README.md":                       file("not a module"),
		".hidden/module.yaml":                       file(""),
	}

	p, err := Load(fsys, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Layout != project.MultiModule || len(p.Modules) != 2 {
		t.Fatalf("layout %s, %d modules", p.Layout, len(p.Modules))
	}

	core := p.Module("core")
	if core == nil || core.Prefix != "core_" || core.HasExposes || !core.HasSchema || !core.HasLock {
		t.Fatalf("core: %+v", core)
	}
	files := make([]string, 0, 4)
	for _, f := range core.SchemaFiles() {
		files = append(files, f.Path)
	}
	want := []string{
		"core/schema/01_table/core_a.sql", "core/schema/01_table/core_b.sql", "core/schema/01_table/sub/x.sql",
		"core/schema/02_view/core_v.sql", "core/schema/Any Dir/y.sql", "core/schema/root.sql",
	}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("schema files %v", files)
	}
	if rel := core.SchemaPath(core.Schema[2]); rel != "01_table/sub/x.sql" {
		t.Fatalf("schema path %q", rel)
	}

	rep := p.Module("rep")
	if rep == nil || rep.Dir != "reports" || !rep.HasExposes || len(rep.Exposes) != 0 || !reflect.DeepEqual(rep.DependsOn, []string{"core"}) {
		t.Fatalf("reports: %+v", rep)
	}
	if len(rep.Migrations) != 3 {
		t.Fatalf("migrations: %+v", rep.Migrations)
	}
	m0, m1, bad := rep.Migrations[0], rep.Migrations[1], rep.Migrations[2]
	if !m0.Valid || m0.Version != 20260101000000 || m0.Description != "" {
		t.Fatalf("m0 %+v", m0)
	}
	if !m1.Valid || m1.Description != "a.b" || bad.Valid {
		t.Fatalf("m1 %+v bad %+v", m1, bad)
	}
	if len(rep.SQLFiles()) != 3 {
		t.Fatalf("SQLFiles: %d", len(rep.SQLFiles()))
	}
}

func TestLoadSingleModule(t *testing.T) {
	p, err := Load(fstest.MapFS{"migrations/20260101000000_init.sql": file("SELECT 1")}, Options{RootName: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Layout != project.SingleModule || len(p.Modules) != 1 || p.Modules[0].Name != "shop" || p.Modules[0].Dir != "." {
		t.Fatalf("project %+v, module %+v", p, p.Modules[0])
	}
	if p.Modules[0].Migrations[0].Path != "migrations/20260101000000_init.sql" {
		t.Fatalf("path %s", p.Modules[0].Migrations[0].Path)
	}

	p, err = Load(fstest.MapFS{"module.yaml": file("name: named\n")}, Options{})
	if err != nil || p.Modules[0].Name != "named" {
		t.Fatalf("named: %v %+v", err, p)
	}
}

func TestLoadErrors(t *testing.T) {
	tests := map[string]struct {
		fsys fstest.MapFS
		want string
	}{
		"empty":       {fstest.MapFS{"README.md": file("x")}, "no modules found"},
		"unknown key": {fstest.MapFS{"a/module.yaml": file("deps: [b]\n")}, `a/module.yaml: unknown key "deps"`},
		"bad yaml":    {fstest.MapFS{"a/module.yaml": file("name: [\n")}, "a/module.yaml"},
		"bad type":    {fstest.MapFS{"a/module.yaml": file("depends_on: core\n")}, "a/module.yaml"},
		"public":      {fstest.MapFS{"a/module.yaml": file("public: [t]\n")}, `unknown key "public"`},
		"layer":       {fstest.MapFS{"a/module.yaml": file("layer: core\n")}, `unknown key "layer"`},
		"object key": {
			fstest.MapFS{"a/module.yaml": file("objects: {t: {except: [naming]}}\n")},
			`objects: t: unknown key "except" (known: allow, replicas, opaque, initial_data)`,
		},
		"initial data of a pattern": {
			fstest.MapFS{"a/module.yaml": file("objects: {'t*': {initial_data: true}}\n")},
			"initial_data needs the exact name of a table",
		},
		"initial data and migrations": {
			fstest.MapFS{
				"a/module.yaml":        file("objects: {t: {initial_data: true}}\n"),
				"a/migrations/1_t.sql": file("SELECT 1;\n"),
			},
			"initial_data is for a module whose migrations another tool runs",
		},
		"object pattern": {fstest.MapFS{"a/module.yaml": file("objects: {'[': {opaque: true}}\n")}, `pattern "["`},
		"object entry":   {fstest.MapFS{"a/module.yaml": file("objects: {t: true}\n")}, "a/module.yaml"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Load(tt.fsys, Options{})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, want %q", err, tt.want)
			}
		})
	}

	_, err := Load(fstest.MapFS{}, Options{})
	if !errors.Is(err, ErrNoModules) {
		t.Fatalf("got %v", err)
	}
}

func TestEmptyManifest(t *testing.T) {
	p, err := Load(fstest.MapFS{"a/module.yaml": file("\n")}, Options{})
	if err != nil || p.Modules[0].Name != "a" || p.Modules[0].Manifest != "a/module.yaml" {
		t.Fatalf("%v %+v", err, p)
	}
}

// TestUnreadableLock: a schema.lock of an older format does not stop loading (schema
// refresh regenerates it); the error is kept for the comparison.
func TestUnreadableLock(t *testing.T) {
	fsys := fstest.MapFS{
		"core/schema/01_table/t.sql": file("CREATE TABLE IF NOT EXISTS t (id UInt64) ENGINE = Log"),
		"core/schema.lock":           file("version: 1\nobjects: {}\n"),
	}
	p, err := Load(fsys, Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Module("core")
	if m.Lock != nil || !m.HasLock || !errors.Is(m.LockErr, project.ErrInvalidLock) ||
		!strings.Contains(m.LockErr.Error(), "core/schema.lock") {
		t.Fatalf("lock %+v, err %v", m.Lock, m.LockErr)
	}
}

// TestConsumerFolders: a folder of tests/contracts/ is a consumer; a symlink is followed
// to a folder inside the root of the fs.FS (os.Root, as the CLI reads it), and one out of
// it or to nothing is a problem, not skipped.
func TestConsumerFolders(t *testing.T) {
	dir := t.TempDir()
	write := func(p, data string) {
		t.Helper()
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, p string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	write("a/module.yaml", "\n")
	write("a/tests/contracts/orders.csv", "name,type\n")
	write("a/tests/contracts/inplace/q.sql", "SELECT 1")
	write("consumers/billing/queries/revenue.sql", "SELECT 1")
	write("consumers/billing/queries/revenue.csv", "name,type\n")
	link("../../../consumers/billing/queries", "a/tests/contracts/billing")
	link("../../../consumers/missing", "a/tests/contracts/gone")
	link("/etc", "a/tests/contracts/abs")
	link("../../../../outside", "a/tests/contracts/out")
	link("../../../consumers/billing/queries/revenue.sql", "a/tests/contracts/file.sql")

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	p, err := Load(root.FS(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	m := p.Module("a")
	got := map[string]string{}
	for _, c := range m.Consumers {
		got[c.Name] = c.Dir + " | " + c.Problem
	}
	want := map[string]string{
		"inplace": "a/tests/contracts/inplace | ",
		"billing": "a/tests/contracts/billing | ",
		"gone": "a/tests/contracts/gone | a symlink to ../../../consumers/missing, which does not exist " +
			"(a git submodule not checked out?)",
		"abs": "a/tests/contracts/abs | a symlink to /etc that cannot be followed (path escapes " +
			"from parent): the folder of a consumer is brought into the repository (a git " +
			"submodule, a copy) and linked by a relative path",
		"out": "a/tests/contracts/out | a symlink to ../../../../outside that cannot be followed (path escapes " +
			"from parent): the folder of a consumer is brought into the " +
			"repository (a git submodule, a copy) and linked by a relative path",
	}
	if !maps.Equal(got, want) {
		t.Errorf("consumers:\n got %v\nwant %v", got, want)
	}
	wantTests := []string{
		"a/tests/contracts/billing/revenue.csv", "a/tests/contracts/billing/revenue.sql",
		"a/tests/contracts/file.sql", "a/tests/contracts/inplace/q.sql", "a/tests/contracts/orders.csv",
	}
	tests := slices.Sorted(slices.Values(m.Tests))
	if !slices.Equal(tests, wantTests) {
		t.Errorf("tests:\n got %v\nwant %v", tests, wantTests)
	}
	if !slices.Equal(m.Contracts, []string{"orders"}) {
		t.Errorf("contracts: %v", m.Contracts)
	}
}

// TestInterruptedDump: a module whose files a dump was replacing when it was killed is
// refused, in either layout; what a dump prepared and did not move is ignored.
func TestInterruptedDump(t *testing.T) {
	for name, c := range map[string]struct {
		path string
		want error
	}{
		"a module":          {"core/.modhouse-dump/old/schema/t.sql", ErrInterruptedDump},
		"a one-module root": {".modhouse-dump/old/schema.lock", ErrInterruptedDump},
		"prepared only":     {"core/.modhouse-dump/new/schema/t.sql", nil},
	} {
		_, err := Load(fstest.MapFS{"core/schema/t.sql": file("CREATE TABLE t"), c.path: file("")}, Options{})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// TestInitialData: the rows are read for a module that declares them or whose lock has
// them, a file over the limit without its content; data/ of another module is its own.
func TestInitialData(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", project.MaxDataBytes+1)
	p, err := Load(fstest.MapFS{
		"a/module.yaml":      file("objects: {t: {initial_data: true}, u: {initial_data: false}}\n"),
		"a/data/t.jsonl":     file("{}\n"),
		"a/data/big.jsonl":   file(big),
		"a/data/README.md":   file("mine"),
		"b/module.yaml":      file(""),
		"b/data/whose.jsonl": file("{}\n"),
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := p.Module("a"), p.Module("b")
	if got := a.InitialData(); !slices.Equal(got, []string{"t"}) || !a.HasInitialData() {
		t.Errorf("initial data of a: %v", got)
	}
	if len(a.Data) != 2 || string(a.Data["t"].Content) != "{}\n" || a.Data["big"].Content != nil ||
		a.Data["big"].Size != int64(len(big)) {
		t.Errorf("files of a: %v", slices.Collect(maps.Keys(a.Data)))
	}
	if b.HasInitialData() || b.Data != nil {
		t.Errorf("files of b: %v", b.Data)
	}
}
