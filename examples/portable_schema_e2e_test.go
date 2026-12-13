//go:build e2e

package examples_test

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestPortableSchemaGuide runs the marked commands in the portable schema guide.
func TestPortableSchemaGuide(t *testing.T) {
	t.Parallel()
	out, source, target := runSchemaGuide(t, "PORTABLE_SCHEMA.md", 6)
	sourceDB, targetDB := chtest.Open(t, source), chtest.Open(t, target)
	if !strings.HasSuffix(strings.TrimSpace(out), "0\nGermany") {
		t.Fatalf("portable schema guide: want an empty target and Germany, got:\n%s", out)
	}
	if name := chtest.Scalar[string](t, sourceDB, "SELECT name FROM countries WHERE id = 1"); name != "France" {
		t.Fatalf("source changed: %s", name)
	}
	if name := chtest.Scalar[string](t, targetDB, "SELECT name FROM countries WHERE id = 1"); name != "Germany" {
		t.Fatalf("target: %s", name)
	}
	if count := chtest.Scalar[uint64](t, sourceDB,
		"SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('modhouse_versions', 'modhouse_lock')"); count != 0 {
		t.Fatal("portable export created state tables in the source")
	}
}

// TestExternalMigratorGuide runs the marked commands of the guide for a database another
// tool migrates.
func TestExternalMigratorGuide(t *testing.T) {
	t.Parallel()
	_, source, target := runSchemaGuide(t, "EXTERNAL_MIGRATOR.md", 5)
	sourceDB, targetDB := chtest.Open(t, source), chtest.Open(t, target)
	const objects = "SELECT name FROM system.tables WHERE database = currentDatabase() ORDER BY name"
	got, want := chtest.Strings(t, targetDB, objects), chtest.Strings(t, sourceDB, objects)
	if !slices.Equal(got, want) || len(got) != 4 {
		t.Fatalf("the new database has %v, want the objects of the source %v", got, want)
	}
}

// runSchemaGuide runs the marked commands, blocks of them, of a guide from a source to a
// target database, and returns their output. Only the disposable server setup is replaced:
// CI supplies two empty databases.
func runSchemaGuide(t *testing.T, guide string, blocks int) (string, chtest.Env, chtest.Env) {
	t.Helper()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("the guide is written for one server")
	}
	if env.HTTPURL == "" {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set")
	}
	source, _ := chtest.NewDatabase(t, env)
	target, _ := chtest.NewDatabase(t, env)
	u, err := url.Parse(source.DSN)
	if err != nil {
		t.Fatal(err)
	}
	if u.User == nil {
		t.Fatal("the guide needs ClickHouse credentials")
	}
	password, _ := u.User.Password()

	page, err := os.ReadFile(filepath.Join("..", "docs", "guides", guide))
	if err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	n := 0
	for _, m := range steps.FindAllSubmatch(page, -1) {
		if string(m[3]) == "bash" {
			script.Write(m[4])
			script.WriteByte('\n')
			n++
		}
	}
	if n != blocks {
		t.Fatalf("%s: %d marked commands, want %d", guide, n, blocks)
	}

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
		"SOURCE_DSN=" + source.DSN, "TARGET_DSN=" + target.DSN,
		"SOURCE_DB=" + source.Database(), "TARGET_DB=" + target.Database(),
		"CH_USER=" + u.User.Username(), "CH_PASSWORD=" + password,
		"CH_HTTP_URL=" + strings.TrimRight(env.HTTPURL, "/"),
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
	}
	if coverageDir, ok := os.LookupEnv("GOCOVERDIR"); ok {
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+coverageDir)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", guide, err, out)
	}

	return string(out), source, target
}
