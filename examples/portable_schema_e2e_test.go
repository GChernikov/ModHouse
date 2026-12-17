//go:build e2e

package examples_test

import (
	"database/sql"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestPortableSchemaGuide runs the marked commands in the portable schema guide.
// Only the disposable server setup is replaced: CI supplies two empty databases.
func TestPortableSchemaGuide(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("the guide is written for one server")
	}
	if env.HTTPURL == "" {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set")
	}
	source, sourceDB := chtest.NewDatabase(t, env)
	target, targetDB := chtest.NewDatabase(t, env)
	u, err := url.Parse(source.DSN)
	if err != nil {
		t.Fatal(err)
	}
	if u.User == nil {
		t.Fatal("the guide needs ClickHouse credentials")
	}
	password, _ := u.User.Password()

	page, err := os.ReadFile(filepath.Join("..", "docs", "guides", "PORTABLE_SCHEMA.md"))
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
	if n != 6 {
		t.Fatalf("portable schema guide: %d marked commands, want 6", n)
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
		t.Fatalf("portable schema guide: %v\n%s", err, out)
	}
	if !strings.HasSuffix(strings.TrimSpace(string(out)), "0\nGermany") {
		t.Fatalf("portable schema guide: want an empty target and Germany, got:\n%s", out)
	}
	if name := chtest.Scalar[string](t, sourceDB, "SELECT name FROM countries WHERE id = 1"); name != "France" {
		t.Fatalf("source changed: %s", name)
	}
	if name := chtest.Scalar[string](t, targetDB, "SELECT name FROM countries WHERE id = 1"); name != "Germany" {
		t.Fatalf("target: %s", name)
	}
	for name, db := range map[string]*sql.DB{"source": sourceDB, "target": targetDB} {
		if count := chtest.Scalar[uint64](t, db,
			"SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('modhouse_versions', 'modhouse_lock')"); count != 0 {
			t.Fatalf("standalone workflow created state tables in the %s", name)
		}
	}
}
