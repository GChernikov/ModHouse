package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/cli"
	"github.com/gchernikov/modhouse/internal/engine"
)

type testDocument struct {
	FormatVersion int             `json:"format_version"`
	Command       string          `json:"command"`
	OK            bool            `json:"ok"`
	RunID         string          `json:"run_id"`
	Result        json.RawMessage `json:"result"`
	Error         *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Messages []struct {
		Level string `json:"level"`
		Code  string `json:"code"`
	} `json:"messages"`
	Steps []any `json:"steps"`
}

// oneDocument parses out as exactly one JSON document.
func oneDocument(t *testing.T, out string) testDocument {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	var d testDocument
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("not a JSON document: %v\n%s", err, out)
	}
	if dec.More() {
		t.Fatalf("more than one JSON document:\n%s", out)
	}
	if d.FormatVersion != 1 || !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(d.RunID) ||
		d.Messages == nil || d.Steps == nil {
		t.Fatalf("document %+v", d)
	}

	return d
}

// With --format json stdout holds one document for every outcome: success, findings, an
// error of usage wherever --format stands.
func TestDocument(t *testing.T) {
	cfg := project(t, shop)
	bad := project(t, map[string]string{
		"modhouse.yaml":                        "modules_dir: modules\n",
		"modules/core/migrations/bad_name.sql": "SELECT 1",
	})
	for name, tc := range map[string]struct {
		args          []string
		code          int
		command, want string
	}{
		"success":            {[]string{"--config", cfg, "lint", "--format", "json"}, 0, "lint", ""},
		"findings":           {[]string{"--config", bad, "--format=json", "lint"}, 2, "lint", "lint_failed"},
		"unknown flag after": {[]string{"--config", cfg, "lint", "--format", "json", "--bogus"}, 1, "lint", "usage"},
		"unknown flag":       {[]string{"--config", cfg, "lint", "--bogus", "--format", "json"}, 1, "lint", "usage"},
		"unknown command":    {[]string{"--format", "json", "bogus"}, 1, "", "usage"},
		"missing value":      {[]string{"--format", "json", "lint", "--module"}, 1, "lint", "usage"},
		"extra argument":     {[]string{"--config", cfg, "--format", "json", "lint", "x"}, 1, "lint", "usage"},
		"bad log level":      {[]string{"--config", cfg, "--format", "json", "--log-level", "loud", "lint"}, 1, "lint", "usage"},
		"required flag":      {[]string{"--config", cfg, "--format", "json", "check", "consistency"}, 1, "check consistency", "usage"},
		"unknown module":     {[]string{"--config", cfg, "--format", "json", "lint", "--module", "nope"}, 1, "lint", "unknown_module"},
		"bad config":         {[]string{"--config", "/nonexistent/m.yaml", "--format", "json", "lint"}, 1, "lint", "config_invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			code, out, errOut := run(t, tc.args...)
			d := oneDocument(t, out)
			if code != tc.code || d.OK != (code == 0) || d.Command != tc.command || (d.Error == nil) != (code == 0) ||
				(d.Error != nil && d.Error.Code != tc.want) {
				t.Fatalf("exit %d, document %+v\nstderr: %s", code, d, errOut)
			}
			if d.Error != nil && !strings.Contains(errOut, "error: "+d.Error.Message) {
				t.Errorf("the error is not on stderr too: %s", errOut)
			}
			// The error is the last message, after the findings of the result.
			if d.Error != nil && (len(d.Messages) == 0 || d.Messages[len(d.Messages)-1].Code != d.Error.Code) {
				t.Errorf("messages %+v", d.Messages)
			}
			if name == "findings" && (len(d.Messages) < 2 || d.Messages[0].Code != "migration_names") {
				t.Errorf("the violations are not in messages: %+v", d.Messages)
			}
		})
	}
}

// MODHOUSE_FORMAT sets the format; every command answers in JSON, version included.
func TestFormatFromEnvironment(t *testing.T) {
	t.Setenv("MODHOUSE_FORMAT", "json")
	code, out, _ := run(t, "version")
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(oneDocument(t, out).Result, &v); code != 0 || err != nil || v.Version != engine.Version {
		t.Fatalf("exit %d, %v: %s", code, err, out)
	}
	// Help prints text of its own.
	if code, out, _ := run(t, "--help"); code != 0 || !strings.Contains(out, "Usage:") || strings.Contains(out, "{") {
		t.Errorf("help: exit %d\n%s", code, out)
	}
}

// --report json=PATH writes the document also with text on stdout, on a failure too; a
// report that cannot be written is an error of the run.
func TestReport(t *testing.T) {
	cfg := project(t, shop)
	path := filepath.Join(t.TempDir(), "report.json")
	code, out, _ := run(t, "--config", cfg, "lint", "--module", "nope", "--report", "json="+path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if d := oneDocument(t, string(data)); code != cli.ExitCodeError || d.OK || d.Error == nil ||
		strings.HasPrefix(out, "{") {
		t.Fatalf("exit %d, report %s, stdout %s", code, data, out)
	}
	missing := filepath.Join(t.TempDir(), "no", "report.json")
	if code, _, errOut := run(t, "--config", cfg, "lint", "--report", "json="+missing); code != cli.ExitCodeError ||
		!strings.Contains(errOut, "report "+missing) {
		t.Fatalf("unwritable report: exit %d\n%s", code, errOut)
	}
}

// With --log-format json every line of stderr is JSON, the final error included, also
// for an error of usage before the flags are parsed.
func TestLogFormatJSON(t *testing.T) {
	cfg := project(t, shop)
	for _, args := range [][]string{
		{"--config", cfg, "--log-format", "json", "lint", "--module", "nope"},
		{"--log-format", "json", "lint", "--bogus"},
	} {
		code, _, errOut := run(t, args...)
		lines := strings.Split(strings.TrimSpace(errOut), "\n")
		var last struct {
			Level string `json:"level"`
			Code  string `json:"code"`
		}
		for _, l := range lines {
			if err := json.Unmarshal([]byte(l), &last); err != nil {
				t.Fatalf("%v: a line of stderr is not JSON: %q", args, l)
			}
		}
		if code != cli.ExitCodeError || last.Level != "error" || last.Code == "" {
			t.Errorf("%v: exit %d, %s", args, code, errOut)
		}
	}
}
