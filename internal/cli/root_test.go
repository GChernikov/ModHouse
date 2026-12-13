package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/cli"
	"github.com/gchernikov/modhouse/internal/engine"
)

func TestVersion(t *testing.T) {
	code, out, errOut := run(t, "version")
	if code != cli.ExitCodeOK {
		t.Fatalf("exit code %d, stderr: %s", code, errOut)
	}
	if got := strings.TrimSpace(out); got != engine.Version {
		t.Fatalf("version output %q, want %q", got, engine.Version)
	}
}

func TestUnknownCommandIsError(t *testing.T) {
	if code, _, errOut := run(t, "no-such-command"); code != cli.ExitCodeError || !strings.Contains(errOut, "error:") {
		t.Fatalf("exit code %d, stderr %q", code, errOut)
	}
}

// TestUnknownSubcommandIsError: a command that only has subcommands refuses another one; a
// script would take its help and exit 0 for a command this binary does not have.
func TestUnknownSubcommandIsError(t *testing.T) {
	for _, args := range [][]string{{"schema", "no-such"}, {"schema", "no-such", "--format", "json"}} {
		if code, out, errOut := run(t, args...); code != cli.ExitCodeError || !strings.Contains(out+errOut, "no-such") {
			t.Errorf("%v: exit code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	for _, args := range [][]string{{"schema"}, {"schema", "--help"}, {"schema", "dump", "--help"}} {
		if code, out, _ := run(t, args...); code != cli.ExitCodeOK || !strings.Contains(out, "Usage:") {
			t.Errorf("%v: exit code %d, stdout %q", args, code, out)
		}
	}
}

// TestWithOutput: the option sets the writers of the root command.
func TestWithOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := cli.Execute(t.Context(), []string{"version"}, cli.WithOutput(&stdout, &stderr)); code != cli.ExitCodeOK || strings.TrimSpace(stdout.String()) != engine.Version {
		t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
