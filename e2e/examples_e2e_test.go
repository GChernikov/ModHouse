//go:build e2e

package e2e_test

import (
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	cproject "github.com/gchernikov/modhouse/internal/project"
)

// exampleDir is examples/shop; the binary runs there, so that check consistency
// resolves the base ref in this repository.
const exampleDir = "../examples/shop"

// TestExampleShop runs examples/shop unchanged in cluster topology (on the two-replica
// cluster of the matrix or on the cluster of one of examples/shop/compose.yml): only
// the connection, the database and the password in modhouse.yaml are replaced. The
// committed schema.lock must match what this ClickHouse version reports.
func TestExampleShop(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("examples/shop is written for a cluster")
	}
	p := &project{t: t, bin: binary(t), env: env}
	dir, err := filepath.Abs(exampleDir)
	if err != nil {
		t.Fatal(err)
	}
	p.dir = dir
	d := p.database()
	d.config = exampleConfig(t, dir, d)

	d.ok("validate")
	contains(t, d.ok("plan"), "mode: fresh", "shop: bootstrap", "reports: bootstrap", "tail: 2 object(s)")
	d.ok("install")
	contains(t, d.ok("install"), "nothing to do")
	contains(t, d.ok("verify"), "shop: 6 present", "reports: 5 present")
	contains(t, d.ok("status"), "shop: installed", "reports: installed")
	// Twice: the scenarios clean up after themselves.
	contains(t, d.ok("test"), "shop: 13 passed, 0 failed", "reports: 12 passed, 0 failed", "25 case(s), 0 failed")
	contains(t, d.ok("test"), "25 case(s), 0 failed")

	// The Down sections of the migrations work.
	contains(t, d.ok("rollback"), "rollback reports/20260120100000_daily_revenue_orders.sql")
	contains(t, d.ok("plan"), "migration reports/migrations/20260120100000_daily_revenue_orders.sql (execute)")
	d.ok("install")
	d.ok("verify")

	// The canonical DDL of the installed objects is the committed schema.lock, whatever
	// version wrote it.
	for _, m := range []string{"shop", "reports"} {
		out := filepath.Join(t.TempDir(), "schema")
		d.ok("dump", "--module", m, "--out", out)
		data, err := os.ReadFile(filepath.Join(filepath.Dir(out), "schema.lock"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := cproject.ParseLock(data)
		if err != nil {
			t.Fatal(err)
		}
		want, err := cproject.ParseLock([]byte(p.read("modules/" + m + "/schema.lock")))
		if err != nil {
			t.Fatal(err)
		}
		for name, o := range want.Objects {
			g := got.Objects[name]
			if g.DDL != o.DDL || g.Kind != o.Kind {
				t.Errorf("schema.lock of %s, %s differs from a dump:\n%s", m, name, ddl.LineDiff(o.DDL, g.DDL))
			}
			if g.Class != o.Class || !maps.Equal(g.After, o.After) {
				t.Errorf("schema.lock of %s, %s: class %s after %v, a dump has class %s after %v",
					m, name, o.Class, o.After, g.Class, g.After)
			}
		}
		if len(got.Objects) != len(want.Objects) {
			t.Errorf("schema.lock of %s: %d objects, a dump has %d", m, len(want.Objects), len(got.Objects))
		}
	}

	// schema/, migrations and schema.lock agree since the base ref (default HEAD: the
	// uncommitted changes of the example).
	base := os.Getenv("MODHOUSE_EXAMPLES_BASE_REF")
	if base == "" {
		base = "HEAD"
	}
	d.ok("check", "consistency", "--base-ref", base)
}

// exampleConfig writes the modhouse.yaml of the example with the connection of the
// target database (and its password in the dictionary source) and returns its path.
func exampleConfig(t *testing.T, dir string, d *target) string {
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
		"CH_DB: shop":                                         "CH_DB: " + d.name(),
		"CH_PASSWORD: shop":                                   "CH_PASSWORD: " + password,
		"modules_dir: modules":                                "modules_dir: " + filepath.Join(dir, "modules"),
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
