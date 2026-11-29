package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/cli"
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
	code := cli.Execute(context.Background(), args, cli.WithOutput(&stdout, &stderr))

	return code, stdout.String(), stderr.String()
}

var shop = map[string]string{
	"modhouse.yaml": "modules_dir: modules\n",
	"modules/core/schema/users.sql": "CREATE TABLE IF NOT EXISTS users (id UInt64) " +
		"ENGINE = MergeTree ORDER BY id",
	"modules/core/schema.lock":                         "version: 6\nmigration: 20260101000000\nobjects:\n  users:\n    kind: table\n    file: users.sql\n    ddl: x\n",
	"modules/core/migrations/20260101000000_users.sql": "SELECT 1",
	"modules/reports/module.yaml":                      "depends_on: [core]\n",
	"modules/reports/migrations/20260102000000_a.sql":  "SELECT 1",
}

func TestValidate(t *testing.T) {
	cfg := project(t, shop)
	code, out, errOut := run(t, "--config", cfg, "lint")
	if code != cli.ExitCodeOK || !strings.Contains(out, "0 error(s), 0 warning(s) in 2 module(s)") {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}

	bad := project(t, map[string]string{
		"modhouse.yaml":                        "modules_dir: modules\n",
		"modules/core/schema/01_table/a.sql":   "CREATE TABLE b (id UInt64) ENGINE = MergeTree ORDER BY id",
		"modules/core/migrations/bad_name.sql": "SELECT 1",
	})
	code, out, _ = run(t, "--config", bad, "lint", "--format", "json")
	if code != cli.ExitCodeFindings {
		t.Fatalf("exit %d, want findings\n%s", code, out)
	}
	var doc struct {
		Result struct {
			Violations []struct {
				Rule string `json:"rule"`
			} `json:"violations"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("json output: %v\n%s", err, out)
	}
	rep := doc.Result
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
		"bad format":     {[]string{"--config", cfg, "lint", "--format", "xml"}, 1, "--format must be text or json"},
		"bad report":     {[]string{"--config", cfg, "lint", "--report", "xml=x"}, 1, "--report must be json=PATH"},
		"missing config": {[]string{"--config", filepath.Join(t.TempDir(), "x.yaml"), "lint"}, 1, "no such file"},
		"unknown module": {[]string{"--config", cfg, "lint", "--module", "nope"}, 1, `unknown module "nope"`},
		"no connection":  {[]string{"--config", cfg, "--dsn", "", "status"}, 1, "no connection"},
		"bad log level":  {[]string{"--config", cfg, "--log-level", "loud", "lint"}, 1, "log-level"},
		"level offset":   {[]string{"--config", cfg, "--log-level", "info+2", "lint"}, 1, "log-level"},
		"bad version":    {[]string{"--config", cfg, "rollback", "--to", "abc"}, 1, "invalid version"},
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

// TestLogLevels: --log-level takes the four levels, warn for warning, in any case.
func TestLogLevels(t *testing.T) {
	cfg := project(t, shop)
	for _, level := range []string{"debug", "info", "warning", "warn", "error", "WARNING"} {
		if code, _, errOut := run(t, "--config", cfg, "--log-level", level, "lint"); code != cli.ExitCodeOK {
			t.Errorf("--log-level %s: exit %d\n%s", level, code, errOut)
		}
	}
}

// TestCheckNeedsBaseRefAndTestEnvironment: modhouse check, check consistency and schema
// refresh refuse to run without a base revision (--base-ref, else base_ref of the config,
// MODHOUSE_BASE_REF over the file), and check without test_environment, before they
// connect anywhere.
func TestCheckNeedsBaseRefAndTestEnvironment(t *testing.T) {
	cfg := project(t, shop)
	dsn := "clickhouse://localhost:1/x"
	for _, args := range [][]string{{"check"}, {"check", "consistency"}, {"schema", "refresh"}} {
		if code, _, errOut := run(t, append([]string{"--config", cfg, "--dsn", dsn}, args...)...); code != cli.ExitCodeError ||
			!strings.Contains(errOut, "no base revision: pass --base-ref, or set base_ref") {
			t.Errorf("%v without a base: %d %s", args, code, errOut)
		}
	}
	notTest := func(name string, cfg string, args ...string) {
		t.Helper()
		if code, _, errOut := run(t, append([]string{"--config", cfg, "--dsn", dsn, "check"}, args...)...); code != cli.ExitCodeError ||
			!strings.Contains(errOut, "not a test environment") {
			t.Errorf("%s: %d %s", name, code, errOut)
		}
	}
	notTest("--base-ref", cfg, "--base-ref", "HEAD")
	withBase := project(t, map[string]string{"modhouse.yaml": "modules_dir: modules\nbase_ref: main\n"})
	notTest("base_ref of the config", withBase)
	t.Setenv("MODHOUSE_BASE_REF", "main")
	notTest("MODHOUSE_BASE_REF", cfg)
}
