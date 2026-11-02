package cli_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/cli"
)

func TestVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.WithOutput(&stdout, &stderr))
	cmd.SetArgs([]string{"version"})

	if code := cli.Execute(context.Background(), cmd); code != cli.ExitCodeOK {
		t.Fatalf("exit code %d, stderr: %s", code, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != modhouse.Version {
		t.Fatalf("version output %q, want %q", got, modhouse.Version)
	}
}

func TestUnknownCommandIsError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cmd := cli.NewRootCommand(cli.WithOutput(&stdout, &stderr))
	cmd.SetArgs([]string{"no-such-command"})

	if code := cli.Execute(context.Background(), cmd); code != cli.ExitCodeError {
		t.Fatalf("exit code %d, want %d", code, cli.ExitCodeError)
	}
	if !strings.Contains(stderr.String(), "error:") {
		t.Fatalf("stderr %q does not contain an error", stderr.String())
	}
}

func TestExitErrorCode(t *testing.T) {
	err := &cli.ExitError{Code: cli.ExitCodeFindings, Err: errors.New("findings")}

	var target *cli.ExitError
	if !errors.As(err, &target) || target.Code != cli.ExitCodeFindings {
		t.Fatalf("ExitError not recognized: %v", err)
	}
}
