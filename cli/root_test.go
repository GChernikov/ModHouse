package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/cli"
)

func TestVersion(t *testing.T) {
	code, out, errOut := run(t, "version")
	if code != cli.ExitCodeOK {
		t.Fatalf("exit code %d, stderr: %s", code, errOut)
	}
	if got := strings.TrimSpace(out); got != modhouse.Version {
		t.Fatalf("version output %q, want %q", got, modhouse.Version)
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
	if code := cli.Execute(t.Context(), cmd); code != cli.ExitCodeOK || strings.TrimSpace(stdout.String()) != modhouse.Version {
		t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}
