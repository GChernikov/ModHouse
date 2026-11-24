//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// project is a modhouse project in a git repository, run by the binary.
type project struct {
	t   *testing.T
	bin string
	dir string
	env chtest.Env
}

// target is a database the binary works on.
type target struct {
	p           *project
	env         chtest.Env
	db          *sql.DB
	topicPrefix string // value of TOPIC_PREFIX
	config      string // --config; empty: modhouse.yaml of the project
}

func newProject(t *testing.T) *project {
	t.Helper()
	p := &project{t: t, bin: binary(t), dir: t.TempDir(), env: chtest.LoadEnv(t)}
	topology := "{mode: single}"
	if p.env.IsCluster() {
		topology = "{mode: cluster, cluster: '{cluster}', insert_quorum: 2}"
	}
	p.write("modhouse.yaml", `connection:
  dsn: "${E2E_DSN}"
  http_url: "${E2E_HTTP_URL}"
topology: `+topology+`
modules_dir: modules
allow_rollback: true
test_environment: true
vars:
  CH_DB: "${E2E_DB}"
  CH_PASSWORD: modhouse
  KAFKA_BROKERS: kafka:9092
  TOPIC_PREFIX: "${E2E_TOPIC_PREFIX}"
dump:
  database_var: CH_DB
`)
	for path, content := range p.env.Files(t, filepath.Join("..", "testdata", "shop")) {
		p.write("modules/shop/"+path, content)
	}
	p.write("modules/reports/module.yaml", "depends_on: [shop]\n")
	p.write("modules/reports/migrations/20260102000000_daily.sql", p.sql("CREATE TABLE IF NOT EXISTS daily@on "+
		"(d Date) ENGINE = MergeTree ORDER BY d\n-- +goose Down\nDROP TABLE IF EXISTS daily@on SYNC"))
	p.git("init", "-q", "-b", "main")
	p.git("add", ".")
	p.git("commit", "-q", "-m", "base")
	p.git("tag", "base")

	return p
}

// bind makes the helpers of p fail t, a phase of TestCLI, until t ends (the phases run
// one after another and build on each other).
func (p *project) bind(t *testing.T) {
	t.Helper()
	parent := p.t
	p.t = t
	t.Cleanup(func() { p.t = parent })
}

func (p *project) sql(s string) string { return p.env.SQL(s) }

func (p *project) write(path, content string) {
	p.t.Helper()
	chtest.WriteFiles(p.t, p.dir, map[string]string{path: content})
}

func (p *project) read(path string) string {
	p.t.Helper()
	data, err := os.ReadFile(filepath.Join(p.dir, filepath.FromSlash(path)))
	if err != nil {
		p.t.Fatal(err)
	}

	return string(data)
}

func (p *project) git(args ...string) {
	p.t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", append([]string{
		"-c", "user.name=e2e", "-c",
		"user.email=e2e@example.com",
	}, args...)...)
	cmd.Dir = p.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		p.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// database creates a new database for the binary.
func (p *project) database() *target {
	p.t.Helper()
	env, db := chtest.NewDatabase(p.t, p.env)

	return &target{p: p, env: env, db: db, topicPrefix: "dev."}
}

func (d *target) name() string { return d.env.Database() }

// run executes the binary in the project directory against the database.
func (d *target) run(args ...string) (int, string, string) {
	d.p.t.Helper()
	if d.config != "" {
		args = append([]string{"--config", d.config}, args...)
	}
	cmd := exec.CommandContext(context.Background(), d.p.bin, args...)
	cmd.Dir = d.p.dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MODHOUSE_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "E2E_DSN="+d.env.DSN, "E2E_DB="+d.name(), "E2E_TOPIC_PREFIX="+d.topicPrefix,
		"E2E_HTTP_URL="+d.env.HTTPURL)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), stdout.String(), stderr.String()
	case err != nil:
		d.p.t.Fatalf("run %v: %v", args, err)
	}

	return 0, stdout.String(), stderr.String()
}

// expect runs the binary, checks the exit code and returns stdout.
func (d *target) expect(code int, args ...string) string {
	d.p.t.Helper()
	got, out, errOut := d.run(args...)
	if got != code {
		d.p.t.Fatalf("modhouse %s: exit %d, want %d\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), got, code,
			out, errOut)
	}

	return out + errOut
}

func (d *target) ok(args ...string) string {
	d.p.t.Helper()

	return d.expect(0, args...)
}

func (d *target) exec(q string) {
	d.p.t.Helper()
	if _, err := d.db.ExecContext(context.Background(), q); err != nil {
		d.p.t.Fatalf("%s: %v", q, err)
	}
}

func (d *target) count(q string) int {
	d.p.t.Helper()

	return int(chtest.Scalar[uint64](d.p.t, d.db, q))
}

func (d *target) hasColumn(column string) bool {
	return d.count("SELECT count() FROM system.columns WHERE database = currentDatabase() AND table = 'orders' "+
		"AND name = '"+column+"'") > 0
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("output does not contain %q:\n%s", w, out)
		}
	}
}

// TestCLI runs every v0.1 command of the binary on one project: install, migrate,
// rollback / reapply, verify, status, dump, diff, schema refresh, adopt, unlock and the
// file commands.
func TestCLI(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	a := p.database()

	var file, version string // the new migration
	if !t.Run("install", func(t *testing.T) {
		p.bind(t)
		// The order of an install comes from schema.lock, which schema refresh writes.
		contains(t, a.expect(2, "lint"), "module has schema files but no schema.lock; run modhouse schema refresh")
		contains(t, a.ok("schema", "refresh", "--base-ref", "base"), "9 object(s) of shop")
		a.ok("lint")
		p.git("add", ".")
		p.git("commit", "-q", "-m", "locks")
		p.git("tag", "-f", "base")
		contains(t, a.ok("plan", "--skip-tag", "external"), "mode: fresh", "shop: bootstrap",
			"schema: 7 object(s), 1 skipped by tag", "tail: 2 object(s), 1 skipped by tag",
			"object shop/orders_queue_mv (skipped by tag)")
		dry := a.ok("install", "--dry-run")
		// The values of variables are shown as their placeholders, unless --show-values.
		contains(t, dry, "CREATE TABLE IF NOT EXISTS orders", "PASSWORD '${CH_PASSWORD}'")
		if strings.Contains(dry, "'modhouse'") {
			t.Fatalf("dry run shows the password:\n%s", dry)
		}
		contains(t, a.ok("install", "--dry-run", "--show-values"), "PASSWORD 'modhouse'")
		if n := a.count("SELECT count() FROM system.tables WHERE database = currentDatabase()"); n != 0 {
			t.Fatalf("dry run created %d tables", n)
		}
		a.ok("install")
		contains(t, a.ok("install"), "nothing to do")
		contains(t, a.ok("verify"), "shop: 9 present", "reports: 0 present")
		contains(t, a.ok("test"), "shop: 19 passed, 0 failed", "19 case(s), 0 failed")
		contains(t, a.ok("test", "--no-scenarios", "--skip-tag", "external"), "shop: 14 passed, 0 failed")
	}) {
		return
	}

	if !t.Run("status", func(t *testing.T) {
		p.bind(t)
		var st struct {
			Mode    string `json:"mode"`
			Modules []struct {
				Name      string `json:"name"`
				Installed bool   `json:"installed"`
				Applied   []struct {
					Version int64 `json:"version"`
					Event   struct {
						Action string `json:"action"`
					} `json:"event"`
				} `json:"applied"`
			} `json:"modules"`
		}
		if err := json.Unmarshal(result(t, a.ok("status", "--format", "json")), &st); err != nil {
			t.Fatal(err)
		}
		if st.Mode != "managed" || len(st.Modules) != 2 || !st.Modules[1].Installed ||
			st.Modules[1].Applied[0].Event.Action != "executed" || st.Modules[0].Applied[0].Event.Action != "bootstrap" {
			t.Fatalf("status %+v", st)
		}
	}) {
		return
	}

	if !t.Run("new migration", func(t *testing.T) {
		p.bind(t)
		// A new migration, named by the current UTC time as the docs say: plan, install,
		// rollback, edit + reapply.
		version = time.Now().UTC().Format("20060102150405")
		file = version + "_add_status.sql"
		p.write("modules/shop/migrations/"+file, p.sql("ALTER TABLE orders@on ADD COLUMN IF NOT EXISTS status String "+
			"DEFAULT 'new'\n-- +goose Down\nALTER TABLE orders@on DROP COLUMN IF EXISTS status"))
		contains(t, a.ok("plan"), "migration shop/migrations/"+file+" (execute)")
		a.ok("install")
		if !a.hasColumn("status") {
			t.Fatal("migration not applied")
		}
		contains(t, a.ok("rollback"), "rollback shop/"+file)
		if a.hasColumn("status") {
			t.Fatal("rollback did not run Down")
		}
		contains(t, a.ok("status"), "pending shop/migrations/"+file+" (last rollback")
		a.ok("install")
		p.write("modules/shop/migrations/"+file, p.sql("ALTER TABLE orders@on ADD COLUMN IF NOT EXISTS status String "+
			"DEFAULT 'new', ADD COLUMN IF NOT EXISTS note String\n-- +goose Down\n"+
			"ALTER TABLE orders@on DROP COLUMN IF EXISTS status, DROP COLUMN IF EXISTS note"))
		contains(t, a.expect(2, "install"), "edited")
		contains(t, a.ok("reapply", version), "apply shop/migrations/"+file)
		if !a.hasColumn("note") {
			t.Fatal("reapply did not apply the new file")
		}
		contains(t, a.ok("rollback", "--from", "20260102000000", "--across-modules", "--dry-run"),
			"rollback shop/"+file, "rollback reports/20260102000000_daily.sql")
	}) {
		return
	}

	if !t.Run("verify", func(t *testing.T) {
		p.bind(t)
		// verify finds a view dropped by hand (on one replica in cluster topology).
		a.exec("DROP VIEW orders_v")
		contains(t, a.expect(2, "verify"), "orders_v")
		contains(t, a.expect(2, "install"), "verify failed")
		a.exec("CREATE VIEW orders_v AS SELECT id, amount FROM orders WHERE amount > 0")
		a.ok("verify")
	}) {
		return
	}

	if !t.Run("schema dump", func(t *testing.T) {
		p.bind(t)
		// dump writes the database as its variable; a live database has no history, so the
		// password is the server's '[HIDDEN]' (rule hidden_secret). Without
		// --objects it would also take daily: reports has no schema/ that declares it.
		out := filepath.Join(t.TempDir(), "schema")
		contains(t, a.ok("schema", "dump", "--module", "shop", "--objects", "orders*", "--out", out), "9 object(s) of shop")
		dict, err := os.ReadFile(filepath.Join(out, "orders_dict.sql"))
		if err != nil {
			t.Fatal(err)
		}
		contains(t, string(dict), "DB '${CH_DB}'", "PASSWORD '[HIDDEN]'", "`${CH_DB}`.orders")
		if _, err := os.Stat(filepath.Join(filepath.Dir(out), "schema.lock")); err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}

	if !t.Run("schema refresh", func(t *testing.T) {
		p.bind(t)
		// schema/ lacks the new migration: a fresh install differs from the upgraded one
		// until schema refresh.
		contains(t, a.expect(2, "check", "consistency", "--base-ref", "base"), "object orders: DDL mismatch",
			"2 module(s), 1 inconsistent")
		// modhouse check finds the forgotten refresh in lint, without a database: the lock
		// does not include the new migration.
		contains(t, a.expect(2, "check", "--base-ref", "base"), "== lint: failed", "[schema_lock_current]",
			"== install: not run", "did not pass: lint")
		b := p.database()
		b.ok("install")
		contains(t, a.expect(2, "diff", "--source", a.env.DSN, "--target", b.env.DSN), "different: orders")
		contains(t, a.ok("schema", "refresh", "--module", "shop", "--base-ref", "base"), "9 object(s) of shop")
		contains(t, p.read("modules/shop/schema/orders.sql"), "`status` String DEFAULT 'new'")
		contains(t, p.read("modules/shop/schema/orders_dict.sql"), "DB '${CH_DB}'")
		contains(t, p.read("modules/shop/schema.lock"), "  orders_dict:\n    kind: dict\n    file: orders_dict.sql\n"+
			"    class: passive\n    after: {orders: source}\n    ddl: |-\n      CREATE DICTIONARY orders_dict")
		contains(t, p.read("modules/shop/schema/kafka/orders_queue.sql"), "kafka_topic_list = '${TOPIC_PREFIX}orders'")
		c := p.database()
		contains(t, c.ok("plan", "--explain", "--module", "shop"),
			"  object orders_dict: passive, dictionary; 3: passive: before the triggers of the module\n"+
				"    after orders (source)",
			"  object orders_queue_mv: initiator, fires on orders_queue (streaming engine Kafka); tail ",
			"  object orders_rmv: initiator, refreshable materialized view; tail ")
		c.ok("install")
		contains(t, a.ok("diff", "--source", a.env.DSN, "--target", c.env.DSN), "0 different")
		contains(t, a.ok("check", "consistency", "--base-ref", "base"), "shop: consistent", "reports: consistent")
		contains(t, a.ok("check", "--base-ref", "base"), "== lint: ok", "shop: bootstrap", "== test: ok",
			"shop: 19 passed, 0 failed", "== consistency: ok", "shop: consistent", "all checks passed")
	}) {
		return
	}

	if !t.Run("check", func(t *testing.T) {
		p.bind(t)
		var checked struct {
			Checks []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"checks"`
		}
		code, stdout, _ := a.run("check", "--base-ref", "base", "--module", "reports", "--format", "json")
		if err := json.Unmarshal(result(t, stdout), &checked); code != 0 || err != nil || len(checked.Checks) != 4 ||
			checked.Checks[3].Status != "ok" {
			t.Fatalf("check --format json: exit %d %+v %v", code, checked, err)
		}
		// A failing contract: consistency passed before it, the test step fails.
		p.write("modules/shop/tests/contracts/orders.yaml", "table: orders\nchecks: [columns]\n"+
			"columns: [{name: amount, type: 'Decimal(18, 3)'}]\n")
		contains(t, a.expect(2, "check", "--base-ref", "base"), "== consistency: ok", "== test: failed",
			"FAIL shop/contract/orders/columns", "did not pass: test")
		if err := os.Remove(filepath.Join(p.dir, "modules", "shop", "tests", "contracts", "orders.yaml")); err != nil {
			t.Fatal(err)
		}
		// A broken migration: the upgrade path of consistency runs it and stops (exit 1, not
		// a finding). modhouse check would stop before, in lint: the lock does not include it.
		p.write("modules/shop/migrations/20260301000000_broken.sql",
			p.sql("ALTER TABLE no_such_table@on ADD COLUMN IF NOT EXISTS x UInt8"))
		contains(t, a.expect(1, "check", "consistency", "--base-ref", "base"), "upgrade path", "no_such_table")
		if err := os.Remove(filepath.Join(p.dir, "modules", "shop", "migrations", "20260301000000_broken.sql")); err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}

	if !t.Run("migration order", func(t *testing.T) {
		p.bind(t)
		// migration_order against the base ref.
		p.write("modules/shop/migrations/20251231000000_old.sql", "SELECT 1")
		contains(t, a.expect(2, "lint", "--base-ref", "base"), "migration_order")
		if err := os.Remove(filepath.Join(p.dir, "modules", "shop", "migrations", "20251231000000_old.sql")); err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}

	if !t.Run("section markers", func(t *testing.T) {
		p.bind(t)
		// A mistyped Down marker would run the rollback as Up: every command stops before
		// any statement. The applied goose migration of the step above is not edited.
		path := "modules/shop/migrations/20260401000000_typo.sql"
		p.write(path, p.sql("SELECT 1;\n-- +goose Dwon\nALTER TABLE orders@on DROP COLUMN IF EXISTS status"))
		for _, cmd := range [][]string{{"lint"}, {"plan"}, {"install"}} {
			contains(t, a.expect(2, cmd...), "20260401000000_typo.sql:2", "unknown goose annotation \"Dwon\"",
				"[section_markers]")
		}
		if !a.hasColumn("status") {
			t.Fatal("the Down section ran")
		}
		if err := os.Remove(filepath.Join(p.dir, path)); err != nil {
			t.Fatal(err)
		}
		contains(t, a.ok("install"), "nothing to do")
	}) {
		return
	}

	if !t.Run("http dsn", func(t *testing.T) {
		p.bind(t)
		// Over HTTP the driver reports no failure of ON CLUSTER on another host: every
		// command refuses such a DSN before connecting.
		for _, cmd := range [][]string{{"lint"}, {"plan"}, {"install"}, {"status"}} {
			contains(t, a.expect(1, append(cmd, "--dsn", "http://default:x@localhost:8123/db")...),
				"HTTP and HTTPS are not supported")
		}
	}) {
		return
	}

	if !t.Run("adopt", func(t *testing.T) {
		p.bind(t)
		// adopt a database that has the schema but no modhouse state, on an environment
		// where the topic prefix is empty: the schema.lock of the refresh holds.
		d := p.database()
		d.topicPrefix = ""
		d.ok("install")
		d.exec(p.sql("DROP TABLE modhouse_versions@on SYNC"))
		contains(t, d.expect(2, "install"), "adopt")
		contains(t, d.expect(2, "adopt"), "no schema/ to compare with: reports")
		contains(t, d.ok("plan", "--adopt", "--module", "shop"), "mode: fresh, adopt", "shop: adopt")
		d.ok("adopt", "--module", "shop")
		contains(t, d.ok("install"), "reports: bootstrap")
		contains(t, d.ok("status"), "shop: installed", "reports: installed")
		// schema refresh with an empty topic prefix keeps every file and the lock as they are.
		before := map[string]string{}
		for _, f := range []string{"schema/kafka/orders_queue.sql", "schema/orders.sql", "schema.lock"} {
			before[f] = p.read("modules/shop/" + f)
		}
		contains(t, d.ok("schema", "refresh", "--module", "shop", "--base-ref", "base"), "9 unchanged kept verbatim")
		for f, content := range before {
			if got := p.read("modules/shop/" + f); got != content {
				t.Errorf("%s changed by schema refresh with an empty prefix:\n%s", f, got)
			}
		}
	}) {
		return
	}

	if !t.Run("unlock", func(t *testing.T) {
		p.bind(t)
		contains(t, a.ok("unlock"), "the lock was free")
	}) {
		return
	}
}

// result is the result of the JSON document of a command (docs/spec/CLI.md, "Output").
func result(t *testing.T, stdout string) json.RawMessage {
	t.Helper()
	var d struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(stdout), &d); err != nil {
		t.Fatalf("not a JSON document: %v\n%s", err, stdout)
	}

	return d.Result
}
