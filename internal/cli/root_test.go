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

// TestWithOutput: the option sets the writers of the root command.
func TestWithOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.WithOutput(&stdout, &stderr))
	cmd.SetArgs([]string{"version"})
	if code := cli.Execute(t.Context(), cmd); code != cli.ExitCodeOK || strings.TrimSpace(stdout.String()) != engine.Version {
		t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
