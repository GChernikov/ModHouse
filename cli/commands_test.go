package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/cli"
	"github.com/gchernikov/modhouse/internal/chtest"
)

// project writes files (path → content) under a new directory with modhouse.yaml and
// returns the path of the config.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	chtest.WriteFiles(t, dir, files)

	return filepath.Join(dir, "modhouse.yaml")
}

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	code := cli.Execute(context.Background(), cmd)

	return code, stdout.String(), stderr.String()
}

var shop = map[string]string{
	"modhouse.yaml": "modules_dir: modules\n",
	"modules/core/schema/users.sql": "CREATE TABLE IF NOT EXISTS users (id UInt64) " +
		"ENGINE = MergeTree ORDER BY id",
	"modules/core/schema.lock":                         "version: 4\nobjects:\n  users:\n    kind: table\n    file: users.sql\n    ddl: x\n",
	"modules/core/migrations/20260101000000_users.sql": "SELECT 1",
	"modules/reports/module.yaml":                      "depends_on: [core]\n",
	"modules/reports/migrations/20260102000000_a.sql":  "SELECT 1",
}

func TestValidate(t *testing.T) {
	cfg := project(t, shop)
	code, out, errOut := run(t, "--config", cfg, "validate")
	if code != cli.ExitCodeOK || !strings.Contains(out, "0 violation(s) in 2 module(s)") {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}

	bad := project(t, map[string]string{
		"modhouse.yaml":                        "modules_dir: modules\n",
		"modules/core/schema/01_table/a.sql":   "CREATE TABLE b (id UInt64) ENGINE = MergeTree ORDER BY id",
		"modules/core/migrations/bad_name.sql": "SELECT 1",
	})
	code, out, _ = run(t, "--config", bad, "validate", "--format", "json")
	if code != cli.ExitCodeFindings {
		t.Fatalf("exit %d, want findings\n%s", code, out)
	}
	var rep struct {
		Violations []struct {
			Rule string `json:"rule"`
		} `json:"violations"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("json output: %v\n%s", err, out)
	}
	got := make([]string, 0, len(rep.Violations))
	for _, v := range rep.Violations {
		got = append(got, v.Rule)
	}
	for _, rule := range []string{"file_object_name", "idempotent_ddl", "migration_names"} {
		if !slices.Contains(got, rule) {
			t.Fatalf("violations %v miss %s", got, rule)
		}
	}
}

func TestErrors(t *testing.T) {
	cfg := project(t, shop)
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"bad format":     {[]string{"--config", cfg, "validate", "--format", "xml"}, 1, "not supported"},
		"text only":      {[]string{"--config", cfg, "--format", "json", "new", "migration", "--module", "core", "x"}, 1, "not supported"},
		"missing config": {[]string{"--config", filepath.Join(t.TempDir(), "x.yaml"), "validate"}, 1, "no such file"},
		"unknown module": {[]string{"--config", cfg, "validate", "--module", "nope"}, 1, `unknown module "nope"`},
		"no connection":  {[]string{"--config", cfg, "--dsn", "", "status"}, 1, "no connection"},
		"bad log level":  {[]string{"--config", cfg, "--log-level", "loud", "validate"}, 1, "log-level"},
		"bad version":    {[]string{"--config", cfg, "rollback", "abc"}, 1, "invalid version"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MODHOUSE_DSN", "")
			code, out, errOut := run(t, tc.args...)
			if code != tc.code || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit %d (want %d)\nstdout: %s\nstderr: %s", code, tc.code, out, errOut)
			}
		})
	}
}

func TestNewMigrationAndRebase(t *testing.T) {
	cfg := project(t, shop)
	dir := filepath.Dir(cfg)
	code, out, errOut := run(t, "--config", cfg, "new", "migration", "--module", "reports", "add", "daily")
	if code != cli.ExitCodeOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	created := strings.TrimSpace(out)
	if !regexp.MustCompile(`modules/reports/migrations/\d{14}_add_daily\.sql$`).MatchString(filepath.ToSlash(created)) {
		t.Fatalf("created %q", created)
	}
	if _, err := os.Stat(created); err != nil {
		t.Fatal(err)
	}
	if c, _, e := run(t, "--config", cfg, "new", "migration", "--module", "nope", "x"); c != 1 ||
		!strings.Contains(e, "unknown module") {
		t.Fatalf("unknown module: exit %d %s", c, e)
	}

	// A branch added two migrations; meanwhile a newer one was merged into core.
	old1 := filepath.Join(dir, "modules", "reports", "migrations", "20260101000001_b.sql")
	old2 := filepath.Join(dir, "modules", "reports", "migrations", "20260101000002_c.sql")
	for _, p := range []string{old1, old2} {
		if err := os.WriteFile(p, []byte("SELECT 1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "modules", "core", "migrations", "29990101000000_future.sql"),
		[]byte("SELECT 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run(t, "--config", cfg, "migration", "rebase", old2, old1)
	if code != cli.ExitCodeOK {
		t.Fatalf("rebase: exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "20260101000001_b.sql -> 29990101000001_b.sql") ||
		!strings.Contains(out, "20260101000002_c.sql -> 29990101000002_c.sql") {
		t.Fatalf("rebase output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "modules", "reports", "migrations", "29990101000002_c.sql")); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := run(t, "--config", cfg, "migration", "rebase", filepath.Join(dir, "modhouse.yaml")); code != 1 {
		t.Fatalf("rebase of a non-migration: exit %d", code)
	}
}

// customRule reports every module, to see a rule registered by a wrapper run.
type customRule struct{}

func (customRule) Name() string { return "every_module" }

func (customRule) Check(c *modhouse.RuleContext) []modhouse.Violation {
	out := make([]modhouse.Violation, 0, len(c.Project.Modules))
	for _, m := range c.Project.Modules {
		out = append(out, modhouse.Violation{Module: m.Name, Message: "seen"})
	}

	return out
}

// The embedding API: a rule of the wrapper runs, may be configured by name in
// modhouse.yaml, and engine options apply after those of the config.
func TestWrapperRulesAndEngineOptions(t *testing.T) {
	validate := func(cfg string, opts ...cli.Option) (int, []string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		cmd := cli.NewRootCommand(append(opts, cli.WithOutput(&stdout, &stderr))...)
		cmd.SetArgs([]string{"--config", cfg, "validate", "--format", "json"})
		code := cli.Execute(t.Context(), cmd)
		var rep struct {
			Violations []struct {
				Rule string `json:"rule"`
			} `json:"violations"`
		}
		if code != cli.ExitCodeError {
			if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
				t.Fatalf("json output: %v\n%s%s", err, stdout.String(), stderr.String())
			}
		}
		rules := make([]string, 0, len(rep.Violations))
		for _, v := range rep.Violations {
			rules = append(rules, v.Rule)
		}
		slices.Sort(rules)

		return code, slices.Compact(rules)
	}
	files := maps.Clone(shop)
	files["modules/core/schema/users.sql"] = "CREATE TABLE users (id UInt64) ENGINE = MergeTree ORDER BY id"
	cfg := project(t, files)
	if code, rules := validate(cfg, cli.WithRules(customRule{})); code != cli.ExitCodeFindings ||
		!slices.Equal(rules, []string{"every_module", "idempotent_ddl"}) {
		t.Fatalf("custom rule: exit %d, rules %v", code, rules)
	}
	if code, rules := validate(cfg, cli.WithRules(customRule{}),
		cli.WithEngineOptions(modhouse.DisableRules("idempotent_ddl"))); code != cli.ExitCodeFindings ||
		!slices.Equal(rules, []string{"every_module"}) {
		t.Fatalf("engine option: exit %d, rules %v", code, rules)
	}

	files["modhouse.yaml"] = "modules_dir: modules\nrules: {every_module: {enabled: false, level: 2}}\n"
	cfg = project(t, files)
	if code, rules := validate(cfg, cli.WithRules(customRule{})); code != cli.ExitCodeFindings ||
		!slices.Equal(rules, []string{"idempotent_ddl"}) {
		t.Fatalf("custom rule turned off in the config: exit %d, rules %v", code, rules)
	}
	if code, _ := validate(cfg); code != cli.ExitCodeError {
		t.Fatalf("a rule of no wrapper in the config: exit %d", code)
	}
}

// TestCheckNeedsBaseRefAndTestEnvironment: modhouse check refuses to run without
// --base-ref, and without test_environment before it connects anywhere.
func TestCheckNeedsBaseRefAndTestEnvironment(t *testing.T) {
	cfg := project(t, shop)
	if code, _, errOut := run(t, "--config", cfg, "check"); code != cli.ExitCodeError ||
		!strings.Contains(errOut, "base-ref") {
		t.Errorf("without --base-ref: %d %s", code, errOut)
	}
	if code, _, errOut := run(t, "--config", cfg, "--dsn", "clickhouse://localhost:1/x", "check", "--base-ref",
		"HEAD"); code != cli.ExitCodeError || !strings.Contains(errOut, "not a test environment") {
		t.Errorf("without test_environment: %d %s", code, errOut)
	}
}

// TestWrapperCommand: a command added by a wrapper gets the config and the Engine of the
// invocation; outside a root command it gets an error.
func TestWrapperCommand(t *testing.T) {
	cfg := project(t, shop)
	var stdout, stderr bytes.Buffer
	root := cli.NewRootCommand(cli.WithRules(customRule{}))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.AddCommand(&cobra.Command{
		Use: "modules",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := cli.Config(cmd)
			if err != nil {
				return err
			}
			eng, done, err := cli.Engine(cmd, false)
			if err != nil {
				return err
			}
			defer done()
			p, err := eng.Load()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), c.ModulesDir, len(p.Modules))

			return err
		},
	})
	root.SetArgs([]string{"--config", cfg, "modules"})
	if code := cli.Execute(t.Context(), root); code != cli.ExitCodeOK || strings.TrimSpace(stdout.String()) != "modules 2" {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, stdout.String(), stderr.String())
	}

	if _, err := cli.Config(&cobra.Command{}); err == nil {
		t.Fatal("Config outside a root command")
	}
}
