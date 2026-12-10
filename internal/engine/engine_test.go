package engine_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// one returns the dump of the one module of a schema refresh.
func one(ds []*engine.Dump, err error) (*engine.Dump, error) {
	if err != nil {
		return nil, err
	}

	return ds[0], nil
}

func project() fstest.MapFS {
	return fstest.MapFS{
		"core/schema/users.sql": file(
			"CREATE TABLE IF NOT EXISTS users ON CLUSTER '{cluster}' (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"core/schema.lock":                        file("version: 6\nobjects:\n  users:\n    kind: table\n    file: users.sql\n    ddl: x\n"),
		"reports/module.yaml":                     file("depends_on: [core]\n"),
		"reports/migrations/20260101000000_x.sql": file("SELECT '${BROKERS}'"),
		"other/migrations/20260101000001_y.sql":   file("SELECT '${OTHER}'"),
	}
}

func validate(t *testing.T, fsys fstest.MapFS, opts []engine.Option, run ...engine.RunOption) *engine.ValidationReport {
	t.Helper()
	eng, err := engine.New(nil, fsys, opts...)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := eng.Lint(context.Background(), run...)
	if err != nil {
		t.Fatal(err)
	}

	return rep
}

func rulesOf(rep *engine.ValidationReport) []string {
	out := make([]string, 0, len(rep.Violations))
	for _, v := range rep.Violations {
		out = append(out, v.Rule+":"+v.Module)
	}

	return out
}

func TestValidate(t *testing.T) {
	rep := validate(t, project(), []engine.Option{
		engine.WithTopology(engine.Cluster("{cluster}", "")),
		engine.WithVars(engine.Vars{"BROKERS": "k:9092"}),
	})
	if want := []string{"core", "other", "reports"}; !reflect.DeepEqual(rep.Modules, want) {
		t.Fatalf("modules %v, want %v", rep.Modules, want)
	}
	if want := []string{"variables:other"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v, want %v", rulesOf(rep), want)
	}
	if rep.OK() {
		t.Fatal("report is OK")
	}
}

func TestValidateSelection(t *testing.T) {
	rep := validate(t, project(), nil, engine.Modules("", "reports", ""))
	if want := []string{"core", "reports"}; !reflect.DeepEqual(rep.Modules, want) {
		t.Fatalf("modules %v, want %v", rep.Modules, want)
	}
	if want := []string{"variables:reports"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v", rulesOf(rep))
	}

	eng, _ := engine.New(nil, project())
	_, err := eng.Lint(t.Context(), engine.Modules("nope"))
	var unknown *engine.UnknownModuleError
	if !errors.As(err, &unknown) || unknown.Name != "nope" {
		t.Fatalf("got %v", err)
	}
}

// An error fails the validation, a warning is reported and does not, a disabled rule
// does not run.
func TestRuleLevels(t *testing.T) {
	fsys := fstest.MapFS{"m/schema/t.sql": file("CREATE TABLE t (id UInt8) ENGINE = Memory")}
	skip := engine.SkipProjectErrors("schema_lock")
	for level, want := range map[engine.RuleLevel]struct {
		n  int
		ok bool
	}{"": {1, false}, engine.LevelWarning: {1, true}, engine.LevelDisabled: {0, true}} {
		rep := validate(t, fsys, []engine.Option{skip, engine.WithRuleLevel("idempotent_ddl", level)})
		if level == "" {
			rep = validate(t, fsys, []engine.Option{skip})
		}
		if len(rep.Violations) != want.n || rep.OK() != want.ok {
			t.Errorf("level %q: violations %v, OK %v", level, rulesOf(rep), rep.OK())
		}
	}
}

func TestValidateBaseFS(t *testing.T) {
	base := fstest.MapFS{"m/migrations/20260102000000_a.sql": file("SELECT 1")}
	head := fstest.MapFS{
		"m/migrations/20260102000000_a.sql": file("SELECT 1"),
		"m/migrations/20260101000000_b.sql": file("SELECT 1"),
	}
	if rep := validate(t, head, nil); !rep.OK() {
		t.Fatalf("without base: %v", rep.Violations)
	}
	rep := validate(t, head, nil, engine.BaseFS(base))
	if want := []string{"migration_order:m"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v", rulesOf(rep))
	}
	// The change that adds the first modules: a base without modules is an empty project.
	if rep := validate(t, head, nil, engine.BaseFS(fstest.MapFS{})); !rep.OK() {
		t.Fatalf("empty base: %v", rep.Violations)
	}
}

func TestValidateCycleStillReports(t *testing.T) {
	rep := validate(t, fstest.MapFS{
		"a/module.yaml": file("depends_on: [b]\n"),
		"b/module.yaml": file("depends_on: [a]\n"),
	}, nil)
	if want := []string{"a", "b"}; !reflect.DeepEqual(rep.Modules, want) {
		t.Fatalf("modules %v", rep.Modules)
	}
	if want := []string{"module_graph:a"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v", rulesOf(rep))
	}
}

func TestInstallOrder(t *testing.T) {
	eng, _ := engine.New(nil, project())
	p, err := eng.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, err := engine.InstallOrder(p, "reports")
	if err != nil || !reflect.DeepEqual(got, []string{"core", "reports"}) {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestSingleModuleName(t *testing.T) {
	eng, _ := engine.New(nil, fstest.MapFS{"migrations/20260101000000_a.sql": file("SELECT 1")},
		engine.WithRootModuleName("shop"))
	rep, err := eng.Lint(t.Context())
	if err != nil || !reflect.DeepEqual(rep.Modules, []string{"shop"}) {
		t.Fatalf("got %+v %v", rep, err)
	}
}

func TestTopology(t *testing.T) {
	if engine.SingleNode().Engine() != "MergeTree" || engine.SingleNode().IsCluster() {
		t.Fatal("single")
	}
	c := engine.Cluster("{cluster}", "")
	if !c.IsCluster() || c.Engine() != engine.DefaultClusterStateEngine {
		t.Fatal("cluster default")
	}
	if engine.Cluster("c", "ReplicatedMergeTree").Engine() != "ReplicatedMergeTree" {
		t.Fatal("cluster custom")
	}
}

func TestNewRejectsOutputModeOverride(t *testing.T) {
	_, err := engine.New(nil, project(), engine.WithTopology(engine.Topology{
		Cluster: "{cluster}", Settings: map[string]string{"distributed_ddl_output_mode": "never_throw"},
	}))
	if !errors.Is(err, engine.ErrOutputModeOverride) {
		t.Fatalf("got %v", err)
	}
}

func TestOperationsNeedDatabase(t *testing.T) {
	eng, err := engine.New(nil, project())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Install(t.Context()); !errors.Is(err, engine.ErrNoDatabase) {
		t.Fatalf("install: %v", err)
	}
	if _, err := eng.Rollback(t.Context(), 0); !errors.Is(err, engine.ErrRollbackNotAllowed) {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := eng.Verify(t.Context()); !errors.Is(err, engine.ErrNoDatabase) {
		t.Fatalf("verify: %v", err)
	}
	if _, err := eng.Dump(t.Context(), "core"); !errors.Is(err, engine.ErrNoDatabase) {
		t.Fatalf("dump: %v", err)
	}
	if _, err := one(eng.RefreshSchemas(t.Context(), engine.BaseFS(project()), engine.Modules("core"))); !errors.Is(err, engine.ErrNoDatabase) {
		t.Fatalf("refresh: %v", err)
	}
}

func TestIsFinding(t *testing.T) {
	if !errcode.IsFinding(errcode.Code(fmt.Errorf("wrapped: %w", &engine.EditedMigrationError{}))) {
		t.Fatal("edited migration is a finding")
	}
	if errcode.IsFinding(errcode.Code(engine.ErrNoDatabase)) || errcode.IsFinding(errcode.Code(&engine.UnknownModuleError{})) {
		t.Fatal("errors are not findings")
	}
}

func TestPlanEmpty(t *testing.T) {
	p := &engine.Plan{Modules: []*engine.ModulePlan{{Action: engine.ActionMigrate}}}
	if !p.Empty() {
		t.Fatal("plan without steps is not empty")
	}
	p.Modules = append(p.Modules, &engine.ModulePlan{Action: engine.ActionBootstrap})
	if p.Empty() {
		t.Fatal("bootstrap plan is empty")
	}
}

// TestRefreshChecksBase: schema refresh refuses, before it installs anything, a base ref
// whose schema.lock leaves out a migration of the ref, and a base ref with a migration
// HEAD does not have; a lock of the ref without the migration it includes is checked as
// one that includes none.
func TestRefreshChecksBase(t *testing.T) {
	lock := func(migration string) *fstest.MapFile {
		return file("version: 6\n" + migration + "objects:\n  t: {kind: table, file: t.sql, ddl: x}\n")
	}
	head := fstest.MapFS{
		"m/schema/t.sql":                    file("CREATE TABLE IF NOT EXISTS t (id UInt8) ENGINE = Memory"),
		"m/schema.lock":                     lock("migration: 20260102000000\n"),
		"m/migrations/20260101000000_x.sql": file("SELECT 1"),
		"m/migrations/20260102000000_y.sql": file("SELECT 1"),
	}
	for name, tc := range map[string]struct {
		base fstest.MapFS
		want string // "" when the base is accepted
	}{
		"base": {fstest.MapFS{
			"m/schema/t.sql": head["m/schema/t.sql"], "m/schema.lock": lock("migration: 20260101000000\n"),
			"m/migrations/20260101000000_x.sql": head["m/migrations/20260101000000_x.sql"],
		}, ""},
		"no modules": {fstest.MapFS{}, ""},
		"lock behind": {fstest.MapFS{
			"m/schema/t.sql": head["m/schema/t.sql"], "m/schema.lock": lock("migration: 20260101000000\n"),
			"m/migrations/20260101000000_x.sql": head["m/migrations/20260101000000_x.sql"],
			"m/migrations/20260102000000_y.sql": head["m/migrations/20260102000000_y.sql"],
		}, "pick an earlier base ref"},
		"no migration in the lock": {fstest.MapFS{
			"m/schema/t.sql": head["m/schema/t.sql"], "m/schema.lock": lock(""),
			"m/migrations/20260101000000_x.sql": head["m/migrations/20260101000000_x.sql"],
		}, "up to 0, not 20260101000000"},
		"ahead of HEAD": {fstest.MapFS{
			"m/schema/t.sql": head["m/schema/t.sql"], "m/schema.lock": lock("migration: 20260103000000\n"),
			"m/migrations/20260101000000_x.sql": head["m/migrations/20260101000000_x.sql"],
			"m/migrations/20260103000000_z.sql": file("SELECT 1"),
		}, "20260103000000_z.sql is at the base ref but not in HEAD"},
	} {
		t.Run(name, func(t *testing.T) {
			eng, err := engine.New(nil, head)
			if err != nil {
				t.Fatal(err)
			}
			_, err = eng.RefreshSchemas(context.Background(), engine.BaseFS(tc.base), engine.Modules("m"))
			var be *engine.BaseRefError
			switch {
			case tc.want == "" && !errors.Is(err, engine.ErrNoDatabase):
				t.Fatalf("accepted base: %v", err)
			case tc.want != "" && (!errors.As(err, &be) || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

// TestRefreshRefusesUnmodeled: before it installs anything, schema refresh refuses a
// CREATE FUNCTION of a new migration and, with --module, a new migration of a module it
// installs and does not refresh and a statement that changes an object of such a module.
func TestRefreshRefusesUnmodeled(t *testing.T) {
	base := fstest.MapFS{
		"core/schema/t.sql":                       file("CREATE TABLE IF NOT EXISTS t (id UInt8) ENGINE = Memory"),
		"core/migrations/20260101000000_x.sql":    file("SELECT 1"),
		"reports/module.yaml":                     file("depends_on: [core]\n"),
		"reports/schema/r.sql":                    file("CREATE TABLE IF NOT EXISTS r (id UInt8) ENGINE = Memory"),
		"reports/migrations/20260101000001_y.sql": file("CREATE FUNCTION old AS (x) -> x"),
	}
	head := maps.Clone(base)
	head["core/migrations/20260102000000_c.sql"] = file("ALTER TABLE t ADD COLUMN IF NOT EXISTS b UInt8")
	head["reports/migrations/20260102000001_r.sql"] = file("CREATE OR REPLACE FUNCTION f AS (x) -> x;\n" +
		"ALTER TABLE t ADD COLUMN IF NOT EXISTS a UInt8;\nALTER TABLE r ADD COLUMN IF NOT EXISTS a UInt8;\n" +
		"-- +modhouse down\nCREATE FUNCTION g AS (x) -> x;\n")
	eng, err := engine.New(nil, head)
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.RefreshSchemas(context.Background(), engine.BaseFS(base), engine.Modules("reports"))
	var ue *engine.UnmodeledError
	if !errors.As(err, &ue) || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("got %v", err)
	}
	want := []string{
		"core/migrations/20260102000000_c.sql: a new migration of module core",
		"reports/migrations/20260102000001_r.sql:1: CREATE FUNCTION",
		"reports/migrations/20260102000001_r.sql:2: ALTER changes t of module core",
	}
	if len(ue.Problems) != len(want) {
		t.Fatalf("problems:\n%s", strings.Join(ue.Problems, "\n"))
	}
	for i, w := range want {
		if !strings.HasPrefix(ue.Problems[i], w) {
			t.Errorf("problem %d: %s, want %s…", i, ue.Problems[i], w)
		}
	}
	// Both modules refreshed: only the function.
	_, err = eng.RefreshSchemas(context.Background(), engine.BaseFS(base), engine.Modules("core", "reports"))
	if !errors.As(err, &ue) || len(ue.Problems) != 1 || !strings.Contains(ue.Problems[0], "CREATE FUNCTION") {
		t.Fatalf("both modules: %v", err)
	}
}

// Model checks must neither accept ownership from a historical CREATE nor
// require the external migrator's files to satisfy native migration rules.
func TestLintSchema(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"m/module.yaml":                        file("prefix: m_\nexposes: [old]\n"),
		"m/schema/t.sql":                       file("CREATE TABLE IF NOT EXISTS t (id UInt64) ENGINE = Memory"),
		"m/schema.lock":                        file("version: 6\nobjects:\n  t:\n    kind: table\n    file: t.sql\n" +
			"    ddl: CREATE TABLE t (id UInt64) ENGINE = Memory\n"),
		"m/migrations/external.sql":            file("CREATE TABLE IF NOT EXISTS old (id UInt64) ENGINE = Memory"),
		"m/migrations/20260101000000_init.sql": file("SELECT '${UNKNOWN}'"),
	}
	eng, err := engine.New(nil, fsys)
	if err != nil {
		t.Fatal(err)
	}
	native, err := eng.Lint(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model, err := eng.LintSchema(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rulesOf(native), "migration_names:m") ||
		!slices.Contains(rulesOf(native), "variables:m") ||
		slices.Contains(rulesOf(native), "module_visibility:m") {
		t.Fatalf("native lint changed: %v", native.Violations)
	}
	got := rulesOf(model)
	if !slices.Contains(got, "module_visibility:m") || !slices.Contains(got, "module_prefix:m") ||
		slices.Contains(got, "migration_names:m") || slices.Contains(got, "variables:m") {
		t.Fatalf("schema lint must validate current objects, not migration history: %v", model.Violations)
	}
	delete(fsys, "m/migrations/external.sql")
	delete(fsys, "m/migrations/20260101000000_init.sql")
	without, err := eng.LintSchema(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(model, without) {
		t.Fatalf("schema lint depends on migration files: %v versus %v", model, without)
	}
}

// unreadableMigrationFS simulates an external migration file which cannot be
// opened. The inventory and public model must never attempt to read it.
type unreadableMigrationFS struct {
	fs.FS
}

func (f unreadableMigrationFS) Open(name string) (fs.File, error) {
	if name == "m/migrations/1_external.sql" {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}

	return f.FS.Open(name)
}

func TestInventoryWithoutMigrationFiles(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"m/schema/t.sql":                     file("CREATE TABLE t (id UInt64) ENGINE = Memory"),
		"m/migrations/1_external.sql":        file("SELECT 1"),
		"m/tests/contracts/client/query.sql": file("SELECT id FROM t"),
	}
	eng, err := engine.New(nil, unreadableMigrationFS{FS: fsys})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Load(); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("native load must read migrations: %v", err)
	}
	inv, err := eng.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Modules) != 1 || inv.Owners["t"] != "m" {
		t.Fatalf("wrong inventory: %+v", inv)
	}
	m := inv.Modules[0]
	if len(m.Consumers) != 1 || m.Consumers[0].Name != "client" {
		t.Fatalf("consumer metadata lost: %+v", m.Consumers)
	}
	if _, err := eng.PublicObjects(); err != nil {
		t.Fatal(err)
	}
}

// The native lock boundary can be checked without creating a database.
func TestCheckMigrationBoundary(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"a/module.yaml":        file("depends_on: [b]\n"),
		"a/schema.lock":        file("version: 6\nobjects: {}\n"),
		"a/migrations/1.sql":   file("SELECT 1"),
		"b/schema.lock":        file("version: 6\nobjects: {}\n"),
		"b/migrations/2_b.sql": file("SELECT 2"),
	}
	eng, err := engine.New(nil, fsys)
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.CheckMigrationBoundary(engine.Modules("a")); err != nil {
		t.Fatalf("unselected dependency and invalid version must not be reported: %v", err)
	}
	var stale *engine.SchemaLockError
	err = eng.CheckMigrationBoundary()
	if !errors.As(err, &stale) || len(stale.Stale) != 1 || stale.Stale[0] != "b/b/migrations/2_b.sql" {
		t.Fatalf("expected stale native lock for b: %v", err)
	}
}
