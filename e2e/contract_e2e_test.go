//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// contractDoc is the part of the JSON document a wrapper reads (docs/spec/OUTPUT.md,
// "Output").
type contractDoc struct {
	OK    bool `json:"ok"`
	Error *struct {
		Code           string `json:"code"`
		ClickHouseCode int32  `json:"clickhouse_code"` //nolint:tagliatelle // the name of the spec
		Module         string `json:"module"`
		File           string `json:"file"`
		Statement      int    `json:"statement"`
	} `json:"error"`
	Messages []struct {
		Code string `json:"code"`
	} `json:"messages"`
	Steps []struct {
		Version int64  `json:"version"`
		Action  string `json:"action"`
		Outcome string `json:"outcome"`
	} `json:"steps"`
}

// contract is a project of one migration-only module run by the binary with --format
// json against a database of its own.
type contract struct {
	t   *testing.T
	bin string
	dir string
	env chtest.Env
	db  *sql.DB
	// topology is the topology of modhouse.yaml for the environment.
	topology string
}

func newContract(t *testing.T) *contract {
	t.Helper()
	env := chtest.LoadEnv(t)
	c := &contract{t: t, bin: binary(t), dir: t.TempDir()}
	c.env, c.db = chtest.NewDatabase(t, env)
	c.topology = "{mode: single}"
	if env.IsCluster() {
		c.topology = "{mode: cluster, cluster: '{cluster}'}"
	}
	c.write("modhouse.yaml", "connection:\n  dsn: \"${CONTRACT_DSN}\"\ntopology: "+c.topology+
		"\nmodules_dir: modules\nlock: {timeout: 1s}\n")
	c.write("modules/core/migrations/20260101000000_t.sql", c.env.SQL(
		"CREATE TABLE IF NOT EXISTS t @on (id UInt64) ENGINE = @replicated(t) ORDER BY id;\n"))

	return c
}

func (c *contract) write(path, content string) {
	c.t.Helper()
	chtest.WriteFiles(c.t, c.dir, map[string]string{path: content})
}

func (c *contract) remove(path string) {
	c.t.Helper()
	if err := os.Remove(filepath.Join(c.dir, filepath.FromSlash(path))); err != nil {
		c.t.Fatal(err)
	}
}

// run runs the binary with --format json on dsn and parses its document.
func (c *contract) run(dsn string, args ...string) (int, contractDoc) {
	c.t.Helper()
	cmd := exec.CommandContext(context.Background(), c.bin, append(args, "--format", "json")...)
	cmd.Dir = c.dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MODHOUSE_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "CONTRACT_DSN="+dsn)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			c.t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	var d contractDoc
	if err := json.Unmarshal(stdout.Bytes(), &d); err != nil {
		c.t.Fatalf("%v: not a JSON document: %v\n%s\n%s", args, err, stdout.String(), stderr.String())
	}

	return code, d
}

// expect runs the binary and requires the exit code and the code of the error ("" for
// success).
func (c *contract) expect(exit int, code, dsn string, args ...string) contractDoc {
	c.t.Helper()
	got, d := c.run(dsn, args...)
	errCode := ""
	if d.Error != nil {
		errCode = d.Error.Code
	}
	if got != exit || errCode != code || d.OK != (exit == 0) {
		c.t.Fatalf("%v: exit %d, code %q; want %d, %q", args, got, errCode, exit, code)
	}

	return d
}

// TestContract: the codes of the JSON document beyond the outcomes of TestCommands, on a
// real ClickHouse: credentials the server refuses, the place of a failed statement, the
// order of migrations, the connection cut in the middle of a migration, applied versions
// without a file, the lock held by another run (docs/spec/OUTPUT.md, "Error codes").
func TestContract(t *testing.T) {
	c := newContract(t)
	dsn := c.env.DSN

	wrong, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	wrong.User = url.UserPassword(wrong.User.Username(), "wrong")
	c.expect(1, "config_invalid", wrong.String(), "install") // the server refuses the credentials: no retry
	// The bootstrap of the module records its marker (version 0) and the migration.
	if d := c.expect(0, "", dsn, "install"); len(d.Steps) != 2 || d.Steps[1].Version != 20260101000000 ||
		d.Steps[1].Outcome != "applied" {
		t.Fatalf("steps %+v", d.Steps)
	}

	// A statement the server refuses: its code, the place, a failed step.
	c.write("modules/core/migrations/20260102000000_bad.sql", "SELECT 1;\nSELECT id FROM no_such_table;\n")
	d := c.expect(1, "sql_failed", dsn, "install")
	if d.Error.ClickHouseCode != 60 || d.Error.Module != "core" || d.Error.Statement != 2 ||
		!strings.HasSuffix(d.Error.File, "20260102000000_bad.sql") ||
		len(d.Steps) == 0 || d.Steps[len(d.Steps)-1].Outcome != "failed" {
		t.Fatalf("%+v %+v", d.Error, d.Steps)
	}
	c.remove("modules/core/migrations/20260102000000_bad.sql")

	// A pending migration older than the latest applied: a finding.
	first := "modules/core/migrations/20260101000000_t.sql"
	c.write("modules/core/migrations/20250101000000_old.sql", "SELECT 1;\n")
	c.expect(2, "migration_order", dsn, "install")
	c.remove("modules/core/migrations/20250101000000_old.sql")

	// The connection cut while a statement runs: the outcome is unknown, in the document
	// and in the journal; a run with the connection back completes the work.
	slow := "modules/core/migrations/20260103000000_slow.sql"
	c.write(slow, "SELECT sleep(3);\n")
	p := newProxy(t, dsn)
	go p.cutWhenRunning(t, c.db, "sleep(3)")
	d = c.expect(1, "outcome_unknown", p.dsn, "install")
	if n := len(d.Steps); n == 0 || d.Steps[n-1].Outcome != "unknown" || d.Steps[n-1].Version != 20260103000000 {
		t.Fatalf("steps %+v", d.Steps)
	}
	if a := chtest.Strings(t, c.db, "SELECT action FROM modhouse_versions WHERE version = 20260103000000"); len(a) != 1 ||
		a[0] != "unknown" {
		t.Fatalf("journal %v", a)
	}
	c.expect(0, "", dsn, "install")

	// Applied migrations without a file: a warning of two names, never a refusal.
	c.remove(slow)
	if d := c.expect(0, "", dsn, "install"); !hasMessage(d, "applied_newer_than_files") {
		t.Fatalf("messages %+v", d.Messages)
	}
	c.write(slow, "SELECT sleep(3);\n")
	c.remove(first)
	if d := c.expect(0, "", dsn, "status"); !hasMessage(d, "applied_file_missing") {
		t.Fatalf("messages %+v", d.Messages)
	}
	c.write(first, c.env.SQL("CREATE TABLE IF NOT EXISTS t @on (id UInt64) ENGINE = @replicated(t) ORDER BY id;\n"))

	// The lock held by another run (KeeperMap on a cluster, generations on a single
	// server).
	c.write("modules/core/migrations/20260104000000_slow.sql", "SELECT sleep(3);\n")
	held := make(chan contractDoc)
	go func() {
		_, d := c.run(dsn, "install")
		held <- d
	}()
	waitRunning(t, c.db, "sleep(3)")
	c.expect(1, "lock_conflict", dsn, "install")
	if d := <-held; !d.OK {
		t.Fatalf("the run that held the lock: %+v", d.Error)
	}

	// A run that waited for the lock of a run that failed runs nothing; a run after it
	// runs the migration again (STATE_TABLES.md, "Failed meanwhile").
	c.write("modhouse.yaml", "connection:\n  dsn: \"${CONTRACT_DSN}\"\ntopology: "+c.topology+
		"\nmodules_dir: modules\nlock: {timeout: 30s}\n")
	c.write("modules/core/migrations/20260105000000_fails.sql", "SELECT sleep(3);\nSELECT throwIf(1, 'fails');\n")
	failing := make(chan contractDoc)
	go func() {
		_, d := c.run(dsn, "install")
		failing <- d
	}()
	waitRunning(t, c.db, "sleep(3)")
	if d := c.expect(1, "failed_meanwhile", dsn, "install"); len(d.Steps) != 0 {
		t.Fatalf("the waiting run ran %+v", d.Steps)
	}
	if d := <-failing; d.Error == nil || d.Error.Code != "sql_failed" {
		t.Fatalf("the failing run: %+v", d.Error)
	}
	if a := chtest.Strings(t, c.db, "SELECT action FROM modhouse_versions WHERE version = 20260105000000"); len(a) != 1 ||
		a[0] != "failed" {
		t.Fatalf("journal %v", a)
	}
	c.expect(1, "sql_failed", dsn, "install")

	// rollback: a Down that failed meanwhile leaves its version pending, and the waiting
	// rollback does not take the version before it.
	c.remove("modules/core/migrations/20260105000000_fails.sql")
	c.write("modhouse.yaml", "connection:\n  dsn: \"${CONTRACT_DSN}\"\ntopology: "+c.topology+
		"\nmodules_dir: modules\nallow_rollback: true\nlock: {timeout: 30s}\n")
	c.write("modules/core/migrations/20260106000000_down_fails.sql",
		"SELECT 1;\n-- +modhouse down\nSELECT sleep(3);\nSELECT throwIf(1, 'down fails');\n")
	c.expect(0, "", dsn, "install")
	go func() {
		_, d := c.run(dsn, "rollback")
		failing <- d
	}()
	waitRunning(t, c.db, "sleep(3)")
	c.expect(1, "failed_meanwhile", dsn, "rollback")
	if d := <-failing; d.Error == nil || d.Error.Code != "sql_failed" {
		t.Fatalf("the failing rollback: %+v", d.Error)
	}
	if a := chtest.Strings(t, c.db, "SELECT argMax(action, event_at) FROM modhouse_versions "+
		"WHERE version = 20260104000000 GROUP BY version"); len(a) != 1 || a[0] != "executed" {
		t.Fatalf("the version before: %v", a)
	}

	// The lock is one per database: another database of the server runs its migrations
	// while this one holds its lock (CONFIGURATION.md, "Stands").
	c.write("modules/core/migrations/20260107000000_long.sql",
		"SELECT sleepEachRow(1) FROM numbers(10) SETTINGS max_block_size = 1;\n")
	go func() {
		_, d := c.run(dsn, "install")
		held <- d
	}()
	waitRunning(t, c.db, "sleepEachRow(1)")
	other, otherDB := chtest.NewDatabase(t, chtest.LoadEnv(t))
	stand := make(chan contractDoc)
	go func() {
		_, d := c.run(other.DSN, "install")
		stand <- d
	}()
	waitRunning(t, otherDB, "sleep(3)")
	select {
	case d := <-held:
		t.Fatalf("the run of the first database ended before the other ran: %+v", d.Error)
	default:
	}
	for _, ch := range []chan contractDoc{stand, held} {
		if d := <-ch; !d.OK {
			t.Fatalf("%+v", d.Error)
		}
	}
}

func hasMessage(d contractDoc, code string) bool {
	for _, m := range d.Messages {
		if m.Code == code {
			return true
		}
	}

	return false
}

// proxy forwards TCP connections to the server of a DSN and cuts the live ones on demand,
// accepting new ones after.
type proxy struct {
	dsn   string
	mu    sync.Mutex
	conns []net.Conn
}

func newProxy(t *testing.T, dsn string) *proxy {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	target := u.Host
	u.Host = ln.Addr().String()
	p := &proxy{dsn: u.String()}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", target)
			if err != nil {
				_ = in.Close()

				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
		}
	}()

	return p
}

// cutWhenRunning closes the live connections once a query with text runs on the server.
func (p *proxy) cutWhenRunning(t *testing.T, db *sql.DB, text string) {
	t.Helper()
	waitRunning(t, db, text)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

// waitRunning waits until a query with text runs on the server in the database of db (a
// canceled query of another test may still run there: sleep is not interrupted).
func waitRunning(t *testing.T, db *sql.DB, text string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		err := db.QueryRowContext(context.Background(),
			"SELECT count() FROM system.processes WHERE query LIKE ? AND query NOT LIKE '%system.processes%' "+
				"AND current_database = currentDatabase()", "%"+text+"%").Scan(&n)
		if err == nil && n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("the query did not start")
}
