//go:build e2e

package e2e_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// walkthrough is the block of examples/starter/README.md that this test runs: the first
// bash block after the marker.
var walkthrough = regexp.MustCompile("(?s)<!-- e2e[^>]*-->\\s*```bash\\n(.*?)```")

// TestExampleStarter runs the walkthrough of examples/starter/README.md as it is, in a
// git repository holding a copy of the starter, with the .env of the copy pointing at
// the test database: the commands a user starts with keep working.
func TestExampleStarter(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("examples/starter is written for one server")
	}
	if env.HTTPURL == "" {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set: the walkthrough runs scenarios")
	}
	src, err := filepath.Abs("../examples/starter")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(src, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	block := walkthrough.FindSubmatch(readme)
	if block == nil {
		t.Fatal("examples/starter/README.md: no bash block after <!-- e2e -->")
	}

	dir := filepath.Join(t.TempDir(), "starter")
	run(t, "", "cp", "-R", src, dir)
	dbEnv, _ := chtest.NewDatabase(t, env)
	envFile := "MODHOUSE_DSN=" + dbEnv.DSN + "\nCLICKHOUSE_HTTP_URL=" + dbEnv.HTTPURL + "\nMODHOUSE_TEST_ENVIRONMENT=true\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(envFile), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "git", "init", "-q", "-b", "main")
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "commit", "-qm", "starter")

	// modhouse on the PATH is the binary under test; no MODHOUSE_* of the test leaks in.
	bin := t.TempDir()
	exe, err := filepath.Abs(binary(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(bin, "modhouse")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", string(block[1]))
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		switch {
		case strings.HasPrefix(kv, "MODHOUSE_"):
		case strings.HasPrefix(kv, "PATH="):
			cmd.Env = append(cmd.Env, "PATH="+bin+string(os.PathListSeparator)+strings.TrimPrefix(kv, "PATH="))
		default:
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the walkthrough of examples/starter: %v\n%s", err, out)
	}
	contains(t, string(out), "events: 4 passed, 0 failed", "all checks passed")
}

// run runs a command in dir and fails the test on an error.
func run(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}
