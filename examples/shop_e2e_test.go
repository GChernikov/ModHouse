//go:build e2e

package examples_test

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// binary is the modhouse binary under test.
func binary(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("MODHOUSE_BIN")
	if bin == "" {
		t.Skip("MODHOUSE_BIN is not set; run `make test-e2e`")
	}

	return bin
}

// exampleDir is examples/shop; the binary runs there, so that check (consistency)
// resolves the base ref in this repository.
const exampleDir = "shop"

// TestExampleShop runs examples/shop unchanged in cluster topology (on the two-replica
// cluster of the matrix or on the cluster of one of examples/shop/compose.yml): only
// the connection, the database and the password in modhouse.yaml are replaced. The
// committed schema.lock must match what this ClickHouse version reports.
func TestExampleShop(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("examples/shop is written for a cluster")
	}
	dir, err := filepath.Abs(exampleDir)
	if err != nil {
		t.Fatal(err)
	}
	dbEnv, _ := chtest.NewDatabase(t, env)
	d := &target{t: t, bin: binary(t), dir: dir, env: dbEnv}
	d.config = exampleConfig(t, dir, filepath.Join(dir, "modules"), d)

	d.ok("lint")
	contains(t, d.ok("plan"), "mode: fresh", "shop: bootstrap", "reports: bootstrap", "tail: 4 object(s)")
	d.ok("install")
	contains(t, d.ok("install"), "nothing to do")
	contains(t, d.ok("verify"), "shop: 14 present", "reports: 5 present")
	contains(t, d.ok("status"), "shop: installed", "reports: installed")
	// Twice: the scenarios clean up after themselves.
	contains(t, d.ok("test"), "shop: 27 passed, 0 failed", "reports: 14 passed, 0 failed", "41 case(s), 0 failed")
	contains(t, d.ok("test"), "41 case(s), 0 failed")

	// The Down sections of the migrations work.
	contains(t, d.ok("rollback"), "rollback reports/20260320100000_customer_snapshots_hourly.sql")
	contains(t, d.ok("plan"), "migration reports/migrations/20260320100000_customer_snapshots_hourly.sql (execute)")
	d.ok("install")
	d.ok("verify")

	// schema refresh keeps every file and schema.lock byte for byte, also on a server of
	// another version than the one that wrote the lock. It writes into a copy (a git
	// repository of the example as it is: environments of ci-local run at the same time).
	copyDir := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "cp", "-R", filepath.Join(dir, "modules"), copyDir).
		CombinedOutput(); err != nil {
		t.Fatalf("copy: %v\n%s", err, out)
	}
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "commit", "-qm", "example"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = copyDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	before := exampleFiles(t, copyDir)
	example := d.config
	d.config = exampleConfig(t, dir, filepath.Join(copyDir, "modules"), d)
	contains(t, d.ok("schema", "refresh", "--base-ref", "HEAD"), "14 unchanged kept verbatim", "5 unchanged kept verbatim")
	d.config = example
	after := exampleFiles(t, copyDir)
	for path, data := range before {
		if !bytes.Equal(after[path], data) {
			t.Errorf("schema refresh changed %s:\n%s", path, after[path])
		}
	}
	if len(after) != len(before) {
		t.Errorf("schema refresh wrote %d files, the example has %d", len(after), len(before))
	}

	// schema/, migrations and schema.lock agree since the base ref (default HEAD: the
	// uncommitted changes of the example).
	base := os.Getenv("MODHOUSE_EXAMPLES_BASE_REF")
	if base == "" {
		base = "HEAD"
	}
	d.ok("check", "consistency", "--base-ref", base)
	// The same and the other checks of a project's CI in one run (on the two-replica
	// cluster of the matrix here; make test-examples runs it on the cluster of one).
	contains(t, d.ok("check", "--base-ref", base), "== consistency: ok", "all checks passed")
}

// TestExampleShopHistory runs every migration of examples/shop down and up again: a
// fresh install, a rollback to the earliest version, an install, then the database
// compared with a fresh install. A fresh install only records the migrations and check
// runs those of a pull request: without this test a merged migration never runs again.
// The job project: examples sets MODHOUSE_EXAMPLES_HISTORY (the history is long for the
// cluster environments of the matrix).
func TestExampleShopHistory(t *testing.T) {
	t.Parallel()
	if os.Getenv("MODHOUSE_EXAMPLES_HISTORY") == "" {
		t.Skip("MODHOUSE_EXAMPLES_HISTORY is not set: run by the job project: examples")
	}
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("examples/shop is written for a cluster")
	}
	dir, err := filepath.Abs(exampleDir)
	if err != nil {
		t.Fatal(err)
	}
	migrated := newTarget(t, env, dir)
	fresh := newTarget(t, env, dir)

	migrated.ok("install")
	contains(t, migrated.ok("rollback", "--to", "20260115100000"),
		"rollback shop/20260301100200_orders_exchange.sql",
		"rollback shop/20260125100000_order_statuses.sql")
	contains(t, migrated.ok("install"), "migration shop/migrations/20260415100000_drop_v_orders_daily.sql")
	migrated.ok("verify")
	fresh.ok("install")
	contains(t, migrated.ok("diff", "--source", migrated.env.DSN, "--target", fresh.env.DSN),
		"0 only in source, 0 only in target, 0 different, 0 firing differently")
}

// newTarget is a new database with the modhouse.yaml of the example at dir.
func newTarget(t *testing.T, env chtest.Env, dir string) *target {
	t.Helper()
	dbEnv, _ := chtest.NewDatabase(t, env)
	d := &target{t: t, bin: binary(t), dir: dir, env: dbEnv}
	d.config = exampleConfig(t, dir, filepath.Join(dir, "modules"), d)

	return d
}

// exampleFiles returns the schema files and schema.lock of the modules under dir.
func exampleFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(filepath.Join(dir, "modules"), func(path string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		if rel, _ := filepath.Rel(dir, path); strings.Contains(rel, "/schema/") || de.Name() == "schema.lock" {
			out[path], err = os.ReadFile(path)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// exampleConfig writes the modhouse.yaml of the example with the connection of the
// target database (and its password in the dictionary source) and modules_dir, and
// returns its path.
func exampleConfig(t *testing.T, dir, modules string, d *target) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "modhouse.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(d.env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := u.User.Password()
	cfg := string(data)
	for old, repl := range map[string]string{
		"dsn: clickhouse://default:shop@localhost:19000/shop": "dsn: " + d.env.DSN,
		"http_url: http://localhost:18123":                    "http_url: " + d.env.HTTPURL,
		"CH_DB: shop":                                         "CH_DB: " + d.env.Database(),
		"CH_PASSWORD: shop":                                   "CH_PASSWORD: " + password,
		"modules_dir: modules":                                "modules_dir: " + modules,
	} {
		if strings.Count(cfg, old) != 1 {
			t.Fatalf("examples/shop/modhouse.yaml: %q must occur once", old)
		}
		cfg = strings.Replace(cfg, old, repl, 1)
	}
	path := filepath.Join(t.TempDir(), "modhouse.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// target is a database the binary works on, with the modhouse.yaml of the example.
type target struct {
	t      *testing.T
	bin    string
	dir    string
	env    chtest.Env
	config string
}

// ok runs the binary in the example's directory, requires exit 0 and returns its
// output.
func (d *target) ok(args ...string) string {
	d.t.Helper()
	cmd := exec.CommandContext(context.Background(), d.bin, append([]string{"--config", d.config}, args...)...)
	cmd.Dir = d.dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MODHOUSE_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		d.t.Fatalf("modhouse %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout.String(),
			stderr.String())
	}

	return stdout.String() + stderr.String()
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("output does not contain %q:\n%s", w, out)
		}
	}
}

// fail runs the binary like ok, requires a failure and returns its output.
func (d *target) fail(args ...string) string {
	d.t.Helper()
	cmd := exec.CommandContext(context.Background(), d.bin, append([]string{"--config", d.config}, args...)...)
	cmd.Dir = d.dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MODHOUSE_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		d.t.Fatalf("modhouse %s succeeded:\n%s", strings.Join(args, " "), out)
	}

	return string(out)
}

// git runs git in dir.
func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{
		"-c", "user.name=e2e", "-c", "user.email=e2e@example.com", "-c", "protocol.file.allow=always",
	}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestExampleShopConsumer: the queries of the application billing come into a copy of
// examples/shop as a git submodule (consumers/billing, a repository of its own), and the
// symlink modules/reports/tests/contracts/billing makes them contracts of reports:
// modhouse test describes them, the application runs the same file on the installed
// database, a change of the schema that breaks a query or a column fails its contract,
// and a submodule not checked out is reported, not skipped.
func TestExampleShopConsumer(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("examples/shop is written for a cluster")
	}
	dir, err := filepath.Abs(exampleDir)
	if err != nil {
		t.Fatal(err)
	}
	// billing, a repository of its own.
	billing := filepath.Join(t.TempDir(), "billing")
	if err := os.CopyFS(billing, os.DirFS(filepath.Join(dir, "consumers", "billing"))); err != nil {
		t.Fatal(err)
	}
	git(t, billing, "init", "-q")
	git(t, billing, "add", "-A")
	git(t, billing, "commit", "-qm", "billing")
	// The shop without its stand-in of billing, which comes back as a submodule.
	shop := filepath.Join(t.TempDir(), "shop")
	if out, err := exec.CommandContext(t.Context(), "cp", "-R", dir, shop).CombinedOutput(); err != nil {
		t.Fatalf("copy: %v\n%s", err, out)
	}
	if err := os.RemoveAll(filepath.Join(shop, "consumers")); err != nil {
		t.Fatal(err)
	}
	git(t, shop, "init", "-q")
	git(t, shop, "submodule", "add", "-q", billing, "consumers/billing")
	git(t, shop, "add", "-A")
	git(t, shop, "commit", "-qm", "shop with billing")

	dbEnv, conn := chtest.NewDatabase(t, env)
	d := &target{t: t, bin: binary(t), dir: shop, env: dbEnv}
	d.config = exampleConfig(t, shop, filepath.Join(shop, "modules"), d)
	d.ok("install")
	contains(t, d.ok("test", "--no-scenarios", "--format", "json"),
		`"name": "contract/billing/revenue_by_country"`, `"name": "contract/billing/top_customers"`)

	// The application runs the same file, with the values of its parameters.
	query, err := os.ReadFile(filepath.Join(shop, "consumers", "billing", "queries", "revenue_by_country.sql"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := clickhouse.Context(t.Context(), clickhouse.WithParameters(clickhouse.Parameters{
		"from": "2026-01-01", "to": "2026-01-31",
	}))
	rows, err := conn.QueryContext(ctx, string(query))
	if err != nil {
		t.Fatalf("the query of billing: %v", err)
	}
	defer func() { _ = rows.Close() }()
	if cols, err := rows.Columns(); err != nil || strings.Join(cols, ",") != "country,revenue" {
		t.Fatalf("the columns of the query of billing: %v %v", cols, err)
	}
	for rows.Next() {
		// read to the end: an error of the server comes after the first block
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("the rows of the query of billing: %v", err)
	}

	// A change of the schema breaks billing: its contract fails, naming what.
	alter := func(q string) {
		t.Helper()
		if _, err := conn.ExecContext(t.Context(), "ALTER TABLE reports__daily_revenue ON CLUSTER '"+env.Cluster+
			"' "+q+" SETTINGS alter_sync = 2"); err != nil {
			t.Fatal(err)
		}
	}
	alter("RENAME COLUMN revenue TO amount")
	contains(t, d.fail("test", "--no-scenarios"), "contract/billing/revenue_by_country", "revenue")
	alter("RENAME COLUMN amount TO revenue")
	alter("MODIFY COLUMN revenue Float64")
	contains(t, d.fail("test", "--no-scenarios"), "contract/billing/revenue_by_country",
		"column revenue is Float64, the contract says Decimal(38, 2)")

	// A clone without its submodules: the folder of billing is empty, its symlink leads
	// nowhere; lint names it.
	git(t, shop, "submodule", "--quiet", "deinit", "--force", "consumers/billing")
	contains(t, d.fail("lint"), "the folder of consumer billing cannot be read",
		"a git submodule not checked out?")
}
