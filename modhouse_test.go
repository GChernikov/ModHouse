package modhouse_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// one returns the dump of the one module of a schema refresh.
func one(ds []*modhouse.Dump, err error) (*modhouse.Dump, error) {
	if err != nil {
		return nil, err
	}

	return ds[0], nil
}

func project() fstest.MapFS {
	return fstest.MapFS{
		"core/schema/users.sql": file(
			"CREATE TABLE IF NOT EXISTS users ON CLUSTER '{cluster}' (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"core/schema.lock":                        file("version: 4\nobjects:\n  users:\n    kind: table\n    file: users.sql\n    ddl: x\n"),
		"reports/module.yaml":                     file("depends_on: [core]\n"),
		"reports/migrations/20260101000000_x.sql": file("SELECT '${BROKERS}'"),
		"other/migrations/20260101000001_y.sql":   file("SELECT '${OTHER}'"),
	}
}

func validate(t *testing.T, fsys fstest.MapFS, opts []modhouse.Option, run ...modhouse.RunOption) *modhouse.ValidationReport {
	t.Helper()
	eng, err := modhouse.New(nil, fsys, opts...)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := eng.Validate(context.Background(), run...)
	if err != nil {
		t.Fatal(err)
	}

	return rep
}

func rulesOf(rep *modhouse.ValidationReport) []string {
	out := make([]string, 0, len(rep.Violations))
	for _, v := range rep.Violations {
		out = append(out, v.Rule+":"+v.Module)
	}

	return out
}

func TestValidate(t *testing.T) {
	rep := validate(t, project(), []modhouse.Option{
		modhouse.WithTopology(modhouse.Cluster("{cluster}", "")),
		modhouse.WithVars(modhouse.Vars{"BROKERS": "k:9092"}),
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
	rep := validate(t, project(), nil, modhouse.Modules("", "reports", ""))
	if want := []string{"core", "reports"}; !reflect.DeepEqual(rep.Modules, want) {
		t.Fatalf("modules %v, want %v", rep.Modules, want)
	}
	if want := []string{"variables:reports"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v", rulesOf(rep))
	}

	eng, _ := modhouse.New(nil, project())
	_, err := eng.Validate(context.Background(), modhouse.Modules("nope"))
	var unknown *modhouse.UnknownModuleError
	if !errors.As(err, &unknown) || unknown.Name != "nope" {
		t.Fatalf("got %v", err)
	}
}

type noSelect struct{}

func (noSelect) Name() string { return "no_select" }

func (noSelect) Check(c *modhouse.RuleContext) []modhouse.Violation {
	var out []modhouse.Violation
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			out = append(out, modhouse.Violation{Module: m.Name, Path: mig.Path, Message: "custom"})
		}
	}

	return out
}

func TestCustomAndDisabledRules(t *testing.T) {
	rep := validate(t, project(), []modhouse.Option{
		modhouse.WithRules(noSelect{}),
		modhouse.DisableRules("variables"),
	})
	if want := []string{"no_select:other", "no_select:reports"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v", rulesOf(rep))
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
	rep := validate(t, head, nil, modhouse.BaseFS(base))
	if want := []string{"migration_order:m"}; !reflect.DeepEqual(rulesOf(rep), want) {
		t.Fatalf("violations %v", rulesOf(rep))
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
	eng, _ := modhouse.New(nil, project())
	p, err := eng.Load()
	if err != nil {
		t.Fatal(err)
	}
	got, err := modhouse.InstallOrder(p, "reports")
	if err != nil || !reflect.DeepEqual(got, []string{"core", "reports"}) {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestSingleModuleName(t *testing.T) {
	eng, _ := modhouse.New(nil, fstest.MapFS{"migrations/20260101000000_a.sql": file("SELECT 1")},
		modhouse.WithRootModuleName("shop"))
	rep, err := eng.Validate(context.Background())
	if err != nil || !reflect.DeepEqual(rep.Modules, []string{"shop"}) {
		t.Fatalf("got %+v %v", rep, err)
	}
}

func TestTopology(t *testing.T) {
	if modhouse.SingleNode().Engine() != "MergeTree" || modhouse.SingleNode().IsCluster() {
		t.Fatal("single")
	}
	c := modhouse.Cluster("{cluster}", "")
	if !c.IsCluster() || c.Engine() != modhouse.DefaultClusterStateEngine {
		t.Fatal("cluster default")
	}
	if modhouse.Cluster("c", "ReplicatedMergeTree").Engine() != "ReplicatedMergeTree" {
		t.Fatal("cluster custom")
	}
}

func TestNewRejectsOutputModeOverride(t *testing.T) {
	_, err := modhouse.New(nil, project(), modhouse.WithTopology(modhouse.Topology{
		Cluster: "{cluster}", Settings: map[string]string{"distributed_ddl_output_mode": "never_throw"},
	}))
	if !errors.Is(err, modhouse.ErrOutputModeOverride) {
		t.Fatalf("got %v", err)
	}
}

func TestOperationsNeedDatabase(t *testing.T) {
	eng, err := modhouse.New(nil, project())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Install(context.Background()); !errors.Is(err, modhouse.ErrNoDatabase) {
		t.Fatalf("install: %v", err)
	}
	if _, err := eng.Rollback(context.Background(), 0); !errors.Is(err, modhouse.ErrRollbackNotAllowed) {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := eng.Verify(context.Background()); !errors.Is(err, modhouse.ErrNoDatabase) {
		t.Fatalf("verify: %v", err)
	}
	if _, err := eng.Dump(context.Background(), "core"); !errors.Is(err, modhouse.ErrNoDatabase) {
		t.Fatalf("dump: %v", err)
	}
	if _, err := one(eng.RefreshSchemas(context.Background(), modhouse.BaseFS(project()), modhouse.Modules("core"))); !errors.Is(err, modhouse.ErrNoDatabase) {
		t.Fatalf("refresh: %v", err)
	}
}

func TestNewRejectsBadDumpRule(t *testing.T) {
	_, err := modhouse.New(nil, project(), modhouse.WithDump(modhouse.DumpConfig{
		Replace: []modhouse.ReplaceRule{{Pattern: "(", Replacement: "x"}},
	}))
	if err == nil {
		t.Fatal("invalid dump.replace pattern accepted")
	}
}

func TestIsFinding(t *testing.T) {
	if !modhouse.IsFinding(fmt.Errorf("wrapped: %w", &modhouse.EditedMigrationError{})) {
		t.Fatal("edited migration is a finding")
	}
	if modhouse.IsFinding(modhouse.ErrNoDatabase) || modhouse.IsFinding(&modhouse.InconsistentStateError{}) {
		t.Fatal("errors are not findings")
	}
}

func TestPlanEmpty(t *testing.T) {
	p := &modhouse.Plan{Modules: []*modhouse.ModulePlan{{Action: modhouse.ActionMigrate}}}
	if !p.Empty() {
		t.Fatal("plan without steps is not empty")
	}
	p.Modules = append(p.Modules, &modhouse.ModulePlan{Action: modhouse.ActionBootstrap})
	if p.Empty() {
		t.Fatal("bootstrap plan is empty")
	}
}
