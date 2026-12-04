package cli

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/modtest"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
	"github.com/gchernikov/modhouse/internal/server"
)

// short is a message as level/code/module/object/file:line.
func short(ms []message) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = fmt.Sprintf("%s/%s/%s/%s/%s:%d", m.Level, m.Code, m.Module, m.Object, m.File, m.Line)
	}

	return out
}

// vocabulary are the codes a message may have: the names of the rules, the codes of
// errcode, note, module_dependencies (a rule of modhouse test).
var vocabulary = func() []string {
	out := slices.Concat(errcode.Codes(), errcode.WarningCodes(), []string{"note", project.RuleModuleDependencies})
	for _, r := range slices.Concat(rules.All(), rules.ProjectErrors()) {
		out = append(out, r.Name())
	}

	return out
}()

// Every report projects its findings into messages, with their level, code and place.
func TestReportMessages(t *testing.T) {
	lint := &engine.ValidationReport{
		Violations: []engine.Violation{
			{Rule: "on_cluster", Level: rules.LevelError, Module: "core", Path: "core/schema/t.sql", Line: 3},
			{Rule: "naming", Level: rules.LevelWarning, Module: "core"},
		},
		Notes: []string{"not checked"},
	}
	tests := &modtest.Report{Modules: []modtest.ModuleReport{{Name: "core", Cases: []modtest.Case{
		{Name: "smoke/t"}, {Name: "contract/v/columns", Failure: "f"}, {Name: "dependencies/v", Warning: "w"},
	}}}}
	cons := &check.ConsistencyReport{Modules: []check.ModuleConsistency{{
		Name: "core", Diff: &engine.DiffReport{OnlySource: []string{"t"}, HiddenViewArgs: []string{"v"}},
		Contract:          []string{"c"},
		RoundtripWarnings: []string{"r"},
	}}}
	for name, tc := range map[string]struct {
		result any
		want   []string
	}{
		"lint": {lint, []string{
			"error/on_cluster/core//core/schema/t.sql:3", "warning/naming/core//:0", "info/note///:0",
		}},
		"tests": {tests, []string{
			"error/tests_failed/core/contract/v/columns/:0", "warning/module_dependencies/core/dependencies/v/:0",
		}},
		"consistency": {cons, []string{
			"error/inconsistent/core//:0", "error/public_contract/core//:0", "warning/down_roundtrip/core//:0",
			"warning/hidden_view_args/core//:0",
		}},
		"verify": {
			&engine.VerifyReport{Modules: []engine.ModuleVerification{{Name: "core", Missing: []string{"t"}}}},
			[]string{"error/verify_failed/core/t/:0"},
		},
		"diff": {&engine.DiffReport{OnlyTarget: []string{"t"}, HiddenViewArgs: []string{"v"}}, []string{
			"error/databases_differ//t/:0", "warning/hidden_view_args///:0",
		}},
		"check": {&check.ProjectReport{Checks: []check.Step{
			{Name: "lint", Lint: lint}, {Name: "install", Error: &server.ErrorInfo{
				Code: "sql_failed", Place: errcode.Place{Module: "core", File: "m.sql", Line: 2},
			}},
		}}, []string{
			"error/on_cluster/core//core/schema/t.sql:3", "warning/naming/core//:0", "info/note///:0",
		}},
		"plan": {&engine.Plan{Modules: []*engine.ModulePlan{{Name: "core", AppliedWithoutFile: []engine.WithoutFile{
			{Version: 2, File: "2_b.sql"}, {Version: 5, File: "5_e.sql", NewerThanFiles: true},
		}}}}, []string{"warning/applied_file_missing/core//2_b.sql:0", "warning/applied_newer_than_files/core//5_e.sql:0"}},
		"status": {&engine.Status{Modules: []*engine.ModuleStatus{{Name: "core", Applied: []*engine.AppliedMigration{
			{Version: 1}, {Version: 5, File: "5_e.sql", MissingFile: true, NewerThanFiles: true},
		}}}}, []string{"warning/applied_newer_than_files/core//5_e.sql:0"}},
		"no findings": {&engine.Status{}, []string{}},
	} {
		ms := reportMessages(tc.result)
		if got := short(ms); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s:\n%v\nwant\n%v", name, got, tc.want)
		}
		for _, m := range ms {
			if !slices.Contains(vocabulary, m.Code) {
				t.Errorf("%s: code %q is no rule, no code of errcode, not note", name, m.Code)
			}
		}
	}
}

// The error that stopped the run is the last message, after the project errors it
// carries.
func TestErrMessages(t *testing.T) {
	err := fmt.Errorf("install: %w", &engine.ValidationError{Violations: []engine.Violation{
		{Rule: "migration_names", Level: rules.LevelError, Module: "core", Path: "core/migrations/x.sql"},
	}})
	want := "[error/migration_names/core//core/migrations/x.sql:0 error/project_errors///:0]"
	if got := fmt.Sprint(short(errMessages(err))); got != want {
		t.Errorf("%s", got)
	}
}
