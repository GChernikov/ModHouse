//go:build e2e && fault

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// The faults of a run of the binary (docs/ROADMAP.md, H16, LK): a signal, Keeper paused,
// the lock taken over from a frozen run, the statement killed, the server restarted.
// After each the run prints one JSON document with the code of the cause, the journal
// agrees with the database, and a run after the fault completes the work. The faults of
// the lock run on a single server too (its lock is the generations of a table); the
// faults of Keeper and of replicas need the cluster.
//
// They pause Keeper and servers, so they run alone (suite fault, build tags e2e and
// fault). MODHOUSE_TEST_COMPOSE is the docker compose command of the environment.

// faultProject is a contract project with a short lock TTL (ttl) on the environment, and
// the docker compose command of the environment.
func faultProject(t *testing.T, ttl string) (*contract, string) {
	t.Helper()
	compose := os.Getenv("MODHOUSE_TEST_COMPOSE")
	if compose == "" {
		t.Skip("needs MODHOUSE_TEST_COMPOSE")
	}
	c := newContract(t)
	c.write("modhouse.yaml", "connection:\n  dsn: \"${CONTRACT_DSN}\"\n  settings: {distributed_ddl_task_timeout: 120}\n"+
		"topology: "+c.topology+"\nmodules_dir: modules\nallow_rollback: true\nlock: {ttl: "+ttl+", timeout: 30s}\n")

	return c, compose
}

// clusterFault is faultProject for a fault of Keeper or of a replica.
func clusterFault(t *testing.T, ttl string) (*contract, string) {
	t.Helper()
	if !chtest.LoadEnv(t).IsCluster() {
		t.Skip("a fault of Keeper or of a replica needs the cluster")
	}

	return faultProject(t, ttl)
}

// started is a run of the binary in the background.
type started struct {
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
	begin          time.Time
	done           chan struct{}
	code           int
}

// start runs the binary with --format json in the background.
func (c *contract) start(args ...string) *started {
	c.t.Helper()
	s := &started{done: make(chan struct{})}
	s.cmd = exec.CommandContext(context.Background(), c.bin, append(args, "--format", "json")...)
	s.cmd.Dir = c.dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "MODHOUSE_") {
			s.cmd.Env = append(s.cmd.Env, kv)
		}
	}
	s.cmd.Env = append(s.cmd.Env, "CONTRACT_DSN="+c.env.DSN)
	s.cmd.Stdout, s.cmd.Stderr = &s.stdout, &s.stderr
	s.begin = time.Now()
	if err := s.cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	go func() {
		defer close(s.done)
		if err := s.cmd.Wait(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				s.code = ee.ExitCode()
			} else {
				s.code = -1
			}
		}
	}()
	c.t.Cleanup(func() {
		_ = s.cmd.Process.Signal(syscall.SIGCONT)
		_ = s.cmd.Process.Kill()
		<-s.done
	})

	return s
}

// logOnFailure logs the outcome of the run when the test fails, once the run ends (up to
// limit; its output is not read while it runs): what a run in the background did when the
// run beside it failed, such as a lock it lost and released.
func (s *started) logOnFailure(t *testing.T, limit time.Duration) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		select {
		case <-s.done:
			t.Logf("the run in the background: exit %d\nstdout:\n%s\nstderr:\n%s", s.code, s.stdout.String(),
				s.stderr.String())
		case <-time.After(limit):
			t.Logf("the run in the background did not end within %s", limit)
		}
	})
}

func (s *started) signal(t *testing.T, sig os.Signal) {
	t.Helper()
	if err := s.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
}

// wait waits up to limit for the run and requires exit code 1, the code of its error
// and one JSON document on stdout.
func (s *started) wait(t *testing.T, limit time.Duration, code string) contractDoc {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(limit):
		_ = s.cmd.Process.Signal(syscall.SIGQUIT) // the goroutines of the binary on stderr
		select {
		case <-s.done:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("the run did not end within %s\nstderr:\n%s", limit, s.stderr.String())
	}
	var d contractDoc
	if err := json.Unmarshal(s.stdout.Bytes(), &d); err != nil {
		t.Fatalf("not a JSON document: %v\n%s\nstderr:\n%s", err, s.stdout.String(), s.stderr.String())
	}
	got := ""
	if d.Error != nil {
		got = d.Error.Code
	}
	if s.code != 1 || got != code {
		t.Fatalf("exit %d, code %q after %s; want 1, %q\nstdout:\n%s\nstderr:\n%s", s.code, got,
			time.Since(s.begin).Round(time.Second), code, s.stdout.String(), s.stderr.String())
	}
	t.Logf("ended after %s", time.Since(s.begin).Round(100*time.Millisecond))

	return d
}

// compose runs a docker compose subcommand of the cluster.
func compose(t *testing.T, command string, args ...string) {
	t.Helper()
	line := command + " " + strings.Join(args, " ")
	if out, err := exec.CommandContext(context.Background(), "sh", "-c", line).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", line, err, out)
	}
}

// pause pauses a service of the cluster until the end of the test (or unpause).
func pause(t *testing.T, command, service string) func() {
	t.Helper()
	compose(t, command, "pause", service)
	paused := true
	unpause := func() {
		if paused {
			paused = false
			compose(t, command, "unpause", service)
		}
	}
	t.Cleanup(unpause)

	return unpause
}

// journal is the latest action of the migration of the fault (none without an event).
func (c *contract) journal() []string {
	c.t.Helper()

	return chtest.Strings(c.t, c.db, "SELECT argMax(action, event_at) FROM modhouse_versions "+
		"WHERE module = 'core' AND version = 20260102000000 GROUP BY version")
}

// lockOwner is the owner of the lock ("" when the lock is free): of the KeeperMap row on
// a cluster, of the newest generation not released on a single server.
func (c *contract) lockOwner() string {
	c.t.Helper()
	if c.env.IsCluster() {
		if o := chtest.Strings(c.t, c.db, "SELECT owner FROM modhouse_lock"); len(o) > 0 {
			return o[0]
		}

		return ""
	}
	newest := "FROM system.tables WHERE database = currentDatabase() AND startsWith(name, 'modhouse_lock_g') " +
		"ORDER BY toUInt64(substring(name, 16)) DESC LIMIT 1"
	g := chtest.Strings(c.t, c.db, "SELECT name "+newest)
	if len(g) == 0 {
		return ""
	}
	if r := chtest.Strings(c.t, c.db, "SELECT max(released) FROM "+g[0]); r[0] == "1" {
		return ""
	}

	return chtest.Strings(c.t, c.db, "SELECT comment "+newest)[0]
}

// gateSQL is a migration of table gate for holdGate: 600 blocks of one row, so that a
// read of it with sleepEachRow(1) takes 600 s (the server limits a sleep per block).
const gateSQL = "CREATE TABLE IF NOT EXISTS gate (n UInt64) ENGINE = Memory;\n" +
	"INSERT INTO gate SELECT number FROM numbers(600) " +
	"SETTINGS max_block_size = 1, min_insert_block_size_rows = 1, max_insert_block_size = 1;\n"

// holdGate starts a slow read of table gate (gateSQL) and waits until it runs: while it
// runs, TRUNCATE TABLE gate waits for the exclusive lock of the table, so a statement of
// a run is held until the test releases it. release kills the read; TRUNCATE ends when
// the read has stopped, within about a second (the current sleepEachRow(1)).
func holdGate(t *testing.T, c *contract) func() {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var n uint64
		_ = c.db.QueryRowContext(context.Background(), "SELECT sum(sleepEachRow(1)) FROM gate").Scan(&n)
	}()
	waitRunning(t, c.db, "sum(sleepEachRow(1)) FROM gate")
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		if _, err := c.db.ExecContext(context.Background(), "KILL QUERY WHERE query LIKE "+
			"'%sum(sleepEachRow(1)) FROM gate%' AND query NOT LIKE '%KILL QUERY%' SYNC"); err != nil {
			t.Fatal(err)
		}
		<-done
	}
	t.Cleanup(release)

	return release
}

func TestFaults(t *testing.T) {
	// A signal while a statement runs: the run stops at once, the outcome is unknown, the
	// lock is released, a re-run completes the work.
	t.Run("sigterm during a statement", func(t *testing.T) {
		c, _ := faultProject(t, "1h")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql", "SELECT sleep(3);\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(3)")
		s.signal(t, syscall.SIGTERM)
		s.wait(t, 10*time.Second, "outcome_unknown")
		if a := c.journal(); len(a) != 1 || a[0] != "unknown" {
			t.Fatalf("journal %v", a)
		}
		if o := c.lockOwner(); o != "" {
			t.Fatalf("the lock is held by %s", o)
		}
		c.expect(0, "", c.env.DSN, "install")
	})

	// A statement longer than the TTL: the heartbeat renews the lock while it runs, so a run
	// that waits meanwhile does not take it over; it waits and finds nothing to do. Under a
	// load that delays a heartbeat past the TTL of 3s the first run loses its lock
	// (lock_lost) and releases it, and the waiting run then finds it free and runs the
	// migration: the outcome of the first run is logged when the test fails.
	t.Run("statement longer than the ttl", func(t *testing.T) {
		c, _ := faultProject(t, "3s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql",
			"SELECT sleepEachRow(1) FROM numbers(8) SETTINGS max_block_size = 1;\n")
		s := c.start("install")
		s.logOnFailure(t, 30*time.Second)
		waitRunning(t, c.db, "sleepEachRow(1)")
		if d := c.expect(0, "", c.env.DSN, "install"); len(d.Steps) != 0 || hasMessage(d, "lock_taken_over") {
			t.Fatalf("the waiting run: %+v", d)
		}
		select {
		case <-s.done:
		case <-time.After(30 * time.Second):
			t.Fatal("the run did not end")
		}
		var d contractDoc
		if err := json.Unmarshal(s.stdout.Bytes(), &d); err != nil || s.code != 0 || hasMessage(d, "lock_taken_over") {
			t.Fatalf("the run: exit %d, %v\n%s\n%s", s.code, err, s.stdout.String(), s.stderr.String())
		}
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// The other replica of the shard paused when the journal is written, longer than the
	// TTL: the quorum insert waits for it while Keeper answers and the lock holds, and the
	// event is executed, not unknown (STATE_TABLES.md, "Timeouts").
	t.Run("replica lagging when the journal is written", func(t *testing.T) {
		c, command := clusterFault(t, "5s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql", "SELECT sleep(2);\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(2)")
		unpause := pause(t, command, "ch2") // the replica of ch1 in its shard
		time.Sleep(12 * time.Second)
		unpause()
		select {
		case <-s.done:
		case <-time.After(60 * time.Second):
			t.Fatal("the run did not end")
		}
		if s.code != 0 {
			t.Fatalf("exit %d\n%s\n%s", s.code, s.stdout.String(), s.stderr.String())
		}
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// A signal while Keeper is paused: the run ends within the grace period of a pod
	// (30 s) although it cannot release the lock; a second signal ends it at once; the
	// lock left behind is taken over after its TTL.
	t.Run("sigterm with keeper paused", func(t *testing.T) {
		c, command := clusterFault(t, "5s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql", "SELECT sleep(3);\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(3)")
		unpause := pause(t, command, "keeper")
		s.signal(t, syscall.SIGTERM)
		s.wait(t, 30*time.Second, "outcome_unknown")
		unpause()
		c.expect(0, "", c.env.DSN, "install")
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// A second signal ends the process at once, also while it waits for Keeper.
	t.Run("second signal", func(t *testing.T) {
		c, command := clusterFault(t, "5s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql", "SELECT sleep(3);\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(3)")
		pause(t, command, "keeper")
		s.signal(t, syscall.SIGTERM)
		time.Sleep(time.Second)
		s.signal(t, syscall.SIGTERM)
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			t.Fatal("the second signal did not end the process")
		}
	})

	// Keeper paused while a statement runs, longer than the TTL: the heartbeat is not
	// confirmed, so the run stops before the next statement with lock_lost and writes
	// nothing to the journal; the run after Keeper is back applies the migration once.
	// The statement is held by a gate (holdGate) until the TTL has passed since Keeper was
	// paused, so the outcome does not depend on how long the pause takes.
	t.Run("keeper paused during a run", func(t *testing.T) {
		const ttl = 3 * time.Second
		c, command := clusterFault(t, ttl.String())
		c.write("modules/core/migrations/20260101500000_gate.sql", gateSQL)
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_two.sql", "TRUNCATE TABLE gate SETTINGS lock_acquire_timeout = 60;\n"+
			"CREATE TABLE IF NOT EXISTS marker (id UInt64) ENGINE = Memory;\n")
		release := holdGate(t, c)
		s := c.start("install")
		waitRunning(t, c.db, "TRUNCATE TABLE gate")
		unpause := pause(t, command, "keeper")
		// The last heartbeat confirmed was sent before the pause: after the TTL the lock
		// has expired for the run, whatever the delay of the pause.
		time.Sleep(ttl)
		if n := chtest.Strings(t, c.db, "SELECT count() FROM system.processes WHERE query LIKE '%TRUNCATE TABLE gate%' "+
			"AND query NOT LIKE '%system.processes%' AND current_database = currentDatabase()"); n[0] != "1" {
			t.Fatal("the gate did not hold: TRUNCATE ended before the gate was released")
		}
		release()
		s.wait(t, 30*time.Second, "lock_lost")
		if n := chtest.Strings(t, c.db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
			"AND name = 'marker'"); len(n) != 0 {
			t.Fatal("the statement after the lost lock ran")
		}
		unpause()
		if a := c.journal(); len(a) != 0 {
			t.Fatalf("the run that lost the lock wrote to the journal: %v", a)
		}
		c.expect(0, "", c.env.DSN, "install")
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// The run frozen (SIGSTOP) past its TTL: another run takes the stale lock over and
	// applies the migration; the frozen run, continued, runs no further statement and
	// writes nothing to the journal, so the migration stays applied.
	t.Run("lock taken over from a frozen run", func(t *testing.T) {
		c, _ := faultProject(t, "3s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_two.sql",
			"SELECT sleep(2);\nCREATE TABLE IF NOT EXISTS marker (id UInt64) ENGINE = Memory;\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(2)")
		s.signal(t, syscall.SIGSTOP)
		time.Sleep(5 * time.Second)
		c.expect(0, "", c.env.DSN, "install")
		s.signal(t, syscall.SIGCONT)
		s.wait(t, 30*time.Second, "lock_lost")
		if n := chtest.Strings(t, c.db, "SELECT count() FROM modhouse_versions WHERE version = 20260102000000"); n[0] != "1" {
			t.Fatalf("%s events of the migration, want the one of the run that took the lock over", n[0])
		}
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
		if o := c.lockOwner(); o != "" {
			t.Fatalf("the lock is held by %s", o)
		}
	})

	// A replica paused before a run: preflight cannot read it (code 279), which is worth a
	// retry, not a refused statement; nothing is applied.
	t.Run("replica paused before a run", func(t *testing.T) {
		c, command := clusterFault(t, "1h")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_p.sql", "SELECT 1;\n")
		unpause := pause(t, command, "ch2")
		d := c.start("install").wait(t, 60*time.Second, "database_unavailable")
		if d.Error.ClickHouseCode != 279 || len(d.Steps) != 0 {
			t.Fatalf("%+v %+v", d.Error, d.Steps)
		}
		unpause()
		c.expect(0, "", c.env.DSN, "install")
	})

	// The statement ON CLUSTER killed on the server of the connection while it waits for a
	// paused server: the task stays in the queue and runs when the server is back, so the
	// outcome is unknown, not a failure; the re-run waits for the task and completes.
	t.Run("statement killed while on cluster waits", func(t *testing.T) {
		c, command := clusterFault(t, "1h")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_k.sql", c.env.SQL(
			"SELECT sleep(2);\nCREATE TABLE IF NOT EXISTS killed @on (id UInt64) ENGINE = @replicated(killed) ORDER BY id;\n"))
		s := c.start("install")
		waitRunning(t, c.db, "sleep(2)") // after preflight, which reads every replica
		unpause := pause(t, command, "ch2")
		waitRunning(t, c.db, "CREATE TABLE IF NOT EXISTS killed")
		if _, err := c.db.ExecContext(context.Background(), "KILL QUERY WHERE query LIKE "+
			"'%CREATE TABLE IF NOT EXISTS killed%' AND query NOT LIKE '%KILL QUERY%' SYNC"); err != nil {
			t.Fatal(err)
		}
		d := s.wait(t, 30*time.Second, "outcome_unknown")
		if n := len(d.Steps); n == 0 || d.Steps[n-1].Outcome != "unknown" {
			t.Fatalf("steps %+v", d.Steps)
		}
		unpause()
		c.expect(0, "", c.env.DSN, "install")
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// The server of the connection restarted while a statement ON CLUSTER waits for a
	// paused server: the outcome is unknown; the re-run waits for the task and completes.
	t.Run("server restarted while on cluster waits", func(t *testing.T) {
		c, command := clusterFault(t, "10s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_r.sql", c.env.SQL(
			"SELECT sleep(2);\nCREATE TABLE IF NOT EXISTS restarted @on (id UInt64) ENGINE = @replicated(restarted) ORDER BY id;\n"))
		s := c.start("install")
		waitRunning(t, c.db, "sleep(2)") // after preflight, which reads every replica
		unpause := pause(t, command, "ch2")
		waitRunning(t, c.db, "CREATE TABLE IF NOT EXISTS restarted")
		compose(t, command, "restart", "-t", "5", "ch1")
		s.wait(t, 60*time.Second, "outcome_unknown")
		unpause()
		compose(t, command, "up", "-d", "--wait", "ch1")
		var err error
		for range 30 { // ch1 answers before it serves queries of the database
			if code, _ := c.run(c.env.DSN, "install"); code == 0 {
				err = nil

				break
			}
			err = errors.New("install after the restart did not succeed")
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			t.Fatal(err)
		}
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// The single server restarted while a run holds the lock: the run ends with an unknown
	// outcome, the generation of its lock survives the restart (a table), and the next run
	// takes it over after its TTL, or finds it released, and completes the work.
	t.Run("server restarted while the lock is held", func(t *testing.T) {
		if chtest.LoadEnv(t).IsCluster() {
			t.Skip("on the cluster: server restarted while on cluster waits")
		}
		c, command := faultProject(t, "5s")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql", "SELECT sleep(3);\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(3)")
		compose(t, command, "restart", "-t", "5", "clickhouse")
		s.wait(t, 60*time.Second, "outcome_unknown")
		compose(t, command, "up", "-d", "--wait", "clickhouse")
		var err error
		for range 30 { // the server answers before it serves queries of the database
			if code, _ := c.run(c.env.DSN, "install"); code == 0 {
				err = nil

				break
			}
			err = errors.New("install after the restart did not succeed")
			time.Sleep(2 * time.Second)
		}
		if err != nil {
			t.Fatal(err)
		}
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
		if o := c.lockOwner(); o != "" {
			t.Fatalf("the lock is held by %s", o)
		}
	})

	// Keeper paused when a statement ON CLUSTER is sent: the server cannot tell whether the
	// task reached the queue, so the outcome is unknown; the run after Keeper is back
	// applies the migration once.
	t.Run("keeper paused when on cluster starts", func(t *testing.T) {
		c, command := clusterFault(t, "1h")
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_q.sql", c.env.SQL(
			"SELECT sleep(2);\nCREATE TABLE IF NOT EXISTS queued @on (id UInt64) ENGINE = @replicated(queued) ORDER BY id;\n"))
		s := c.start("install")
		waitRunning(t, c.db, "sleep(2)")
		unpause := pause(t, command, "keeper")
		d := s.wait(t, 120*time.Second, "outcome_unknown")
		t.Logf("clickhouse_code %d", d.Error.ClickHouseCode)
		unpause()
		c.expect(0, "", c.env.DSN, "install")
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})

	// Keeper paused while a statement that does not need it runs: the statement succeeds,
	// its event cannot be written, so the outcome is unknown (the migration runs again),
	// the last step of the version says so, and the run after Keeper is back records it
	// once.
	t.Run("keeper paused before the journal", func(t *testing.T) {
		c, command := clusterFault(t, "10s") // the write of the journal waits while the lock holds
		c.expect(0, "", c.env.DSN, "install")
		c.write("modules/core/migrations/20260102000000_slow.sql", "SELECT sleep(3);\n")
		s := c.start("install")
		waitRunning(t, c.db, "sleep(3)")
		unpause := pause(t, command, "keeper")
		d := s.wait(t, 90*time.Second, "outcome_unknown")
		if n := len(d.Steps); n == 0 || d.Steps[n-1].Version != 20260102000000 || d.Steps[n-1].Outcome != "unknown" {
			t.Fatalf("steps %+v", d.Steps)
		}
		unpause()
		c.expect(0, "", c.env.DSN, "install")
		if a := c.journal(); len(a) != 1 || a[0] != "executed" {
			t.Fatalf("journal %v", a)
		}
	})
	// A signal while Down of rollback runs, and while Up of reapply runs: the outcome is
	// unknown, the version is pending (Down may have run half-way), and install restores
	// it with its idempotent Up.
	for _, tc := range []struct{ name, slow string }{
		{"sigterm during rollback", "down"},
		{"sigterm during reapply", "up"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := faultProject(t, "1h")
			file := "modules/core/migrations/20260102000000_r.sql"
			c.write(file, c.env.SQL("-- +modhouse up\nCREATE TABLE IF NOT EXISTS r @on (id UInt64) "+
				"ENGINE = @replicated(r) ORDER BY id;\n-- +modhouse down\nSELECT sleep(3);\nDROP TABLE IF EXISTS r @on SYNC;\n"))
			c.expect(0, "", c.env.DSN, "install")
			args := []string{"rollback"}
			if tc.slow == "up" {
				c.write(file, c.env.SQL("-- +modhouse up\nSELECT sleep(3);\nCREATE TABLE IF NOT EXISTS r @on "+
					"(id UInt64) ENGINE = @replicated(r) ORDER BY id;\n-- +modhouse down\nDROP TABLE IF EXISTS r @on SYNC;\n"))
				args = []string{"reapply", "20260102000000"}
			}
			s := c.start(args...)
			waitRunning(t, c.db, "sleep(3)")
			s.signal(t, syscall.SIGTERM)
			s.wait(t, 10*time.Second, "outcome_unknown")
			if a := c.journal(); len(a) != 1 || a[0] != "unknown" {
				t.Fatalf("journal %v", a)
			}
			c.expect(0, "", c.env.DSN, "install")
			if a := c.journal(); len(a) != 1 || a[0] == "unknown" {
				t.Fatalf("journal %v", a)
			}
			if n := chtest.Strings(t, c.db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
				"AND name = 'r'"); len(n) != 1 {
				t.Fatal("table r is missing after install")
			}
		})
	}
}
