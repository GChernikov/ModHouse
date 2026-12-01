//go:build e2e

package examples_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// steps are the marked blocks of docs/GET_STARTED.md: a bash block after <!-- e2e -->
// (or <!-- e2e exit=N --> for a step that must fail with N), and the text block after
// <!-- e2e output --> that shows what the step before it prints.
var steps = regexp.MustCompile("(?s)<!-- e2e( exit=(\\d+)| output)?[^>]*-->\\s*```(bash|text)\\n(.*?)```")

// TestGetStarted runs the tutorial of docs/GET_STARTED.md as it is, against a database of
// its own: every marked command runs, a step marked to fail fails with its exit code,
// and every line the page shows as output is printed, in order.
func TestGetStarted(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("the tutorial is written for one server")
	}
	if env.HTTPURL == "" {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set: the tutorial runs a scenario")
	}
	page, err := os.ReadFile(filepath.Join("..", "docs", "GET_STARTED.md"))
	if err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	var shown []string
	n := 0
	for _, m := range steps.FindAllSubmatch(page, -1) {
		kind, exit, body := string(m[1]), string(m[2]), string(m[4])
		switch {
		case kind == " output":
			shown = append(shown, body)
		case exit != "":
			n++
			fmt.Fprintf(&script, "set +e\n(\nset -e\n%s)\nrc=$?\nset -e\n"+
				"if [ \"$rc\" != %s ]; then echo \"step %d: exit $rc, want %s\" >&2; exit 1; fi\n",
				body, exit, n, exit)
		default:
			n++
			script.WriteString(body)
		}
	}
	if n < 5 || len(shown) == 0 {
		t.Fatalf("docs/GET_STARTED.md: %d marked steps, %d outputs", n, len(shown))
	}

	dbEnv, _ := chtest.NewDatabase(t, env)
	bin := t.TempDir()
	exe, err := filepath.Abs(binary(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(bin, "modhouse")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail", "-c", script.String())
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"MODHOUSE_DSN=" + dbEnv.DSN, "CLICKHOUSE_HTTP_URL=" + dbEnv.HTTPURL, "MODHOUSE_TEST_ENVIRONMENT=true",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.com",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "HOME=" + t.TempDir(),
	}
	if coverageDir, ok := os.LookupEnv("GOCOVERDIR"); ok {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+coverageDir)
	}
	for _, kv := range os.Environ() {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			cmd.Env = append(cmd.Env, "PATH="+bin+string(os.PathListSeparator)+path)
		}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the tutorial of docs/GET_STARTED.md: %v\n%s", err, out)
	}
	rest := string(out)
	for _, block := range shown {
		for line := range strings.SplitSeq(strings.TrimSpace(block), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line == "…" {
				continue
			}
			i := strings.Index(rest, line)
			if i < 0 {
				t.Fatalf("docs/GET_STARTED.md shows %q, which the tutorial does not print (in order):\n%s", line, out)
			}
			rest = rest[i+len(line):]
		}
	}
}
