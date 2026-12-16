//go:build integration && fault

package engine_test

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"os/exec"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// The partial ON CLUSTER test (docs/ROADMAP.md, H4; GUESSES row 36): ch2 of the cluster
// of two stops (a) while the triggers are created, (b) when the tail starts. The run
// fails; no object of the tail exists on any replica before every trigger exists on
// every replica; a re-run after ch2 is back completes the install, records every
// migration once and passes verify; data then flows through the trigger and the
// refreshable view.
//
// It stops a server of the cluster, so it runs alone (`make test-fault`, build tag
// fault), never next to the other integration tests. MODHOUSE_TEST_COMPOSE is the
// docker compose command of the cluster.
func TestPartialOnCluster(t *testing.T) {
	env := chtest.LoadEnv(t)
	compose := os.Getenv("MODHOUSE_TEST_COMPOSE")
	if !env.IsCluster() || compose == "" {
		t.Skip("needs the cluster of two and MODHOUSE_TEST_COMPOSE")
	}
	for _, tc := range []struct {
		name string
		// stopAt is the object whose creation finds ch2 stopped.
		stopAt string
		// created are the objects that exist on ch1 after the failed run, absent the
		// objects that must not.
		created, absent []string
	}{
		{"during the triggers", "mv_agg", []string{"src", "agg", "mv_agg"}, []string{"a_tail", "rmv"}},
		{"during the tail", "a_tail", []string{"src", "agg", "mv_agg", "a_tail"}, []string{"rmv"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			partialOnCluster(t, env, compose, tc.stopAt, tc.created, tc.absent)
		})
	}
}

func partialOnCluster(t *testing.T, env chtest.Env, compose, stopAt string, created, absent []string) {
	t.Helper()
	ctx := context.Background()
	fsys := graphFS(env, map[string]string{
		"src.sql": "CREATE TABLE IF NOT EXISTS src@on (k UInt64) " +
			"ENGINE = ReplicatedMergeTree('/clickhouse/{cluster}/tables/{uuid}', '{replica}') ORDER BY k",
		"agg.sql": "CREATE TABLE IF NOT EXISTS agg@on (n UInt64) " +
			"ENGINE = ReplicatedSummingMergeTree('/clickhouse/{cluster}/tables/{uuid}', '{replica}') ORDER BY tuple()",
		"mv_agg.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv_agg@on TO agg AS SELECT count() AS n FROM src",
		"out.sql": "CREATE TABLE IF NOT EXISTS out@on (n UInt64) " +
			"ENGINE = ReplicatedMergeTree('/clickhouse/{cluster}/tables/{uuid}', '{replica}') ORDER BY n",
		// An initiator with ON CLUSTER, first in the tail (ties by name), then an RMV.
		"a_tail.sql": "CREATE OR REPLACE VIEW a_tail@on AS SELECT k FROM src",
		"rmv.sql":    "CREATE MATERIALIZED VIEW IF NOT EXISTS rmv REFRESH EVERY 1 HOUR APPEND TO out AS SELECT count() AS n FROM src",
	})
	fsys["g/migrations/20260101000000_init.sql"] = file("-- +goose Up\nSELECT 1;\n")
	fsys["g/module.yaml"] = file("objects:\n  a_tail: {opaque: true}\n")
	fsys = shopLocks(t, env, fsys)

	db := chtest.Database(t, env)
	stopped := false
	stop := &stopHandler{object: stopAt, stop: func() {
		stopped = true
		run(t, compose+" stop -t 1 ch2")
	}}
	t.Cleanup(func() { run(t, compose+" up -d --wait ch2") }) // whatever happens
	topology := engine.WithTopology(engine.Topology{
		Cluster: "{cluster}", InsertQuorum: 2, Settings: map[string]string{"distributed_ddl_task_timeout": "5"},
	})
	eng := func(opts ...engine.Option) *engine.Engine {
		return testEngine(t, env, db, fsys, append([]engine.Option{topology}, opts...)...)
	}

	_, err := eng(engine.WithLogger(slog.New(stop))).Install(ctx)
	if !stopped || err == nil {
		t.Fatalf("stopped %v, install: %v", stopped, err)
	}
	t.Logf("install with ch2 stopped at %s: %v", stopAt, err)
	onCh1 := objects(t, db)
	for _, o := range created {
		if !onCh1[o] {
			t.Errorf("%s does not exist on ch1", o)
		}
	}
	for _, o := range absent {
		if onCh1[o] {
			t.Errorf("%s exists on ch1 although a trigger is missing on ch2", o)
		}
	}

	run(t, compose+" up -d --wait ch2")
	for _, o := range absent {
		var n uint64
		q := "SELECT count() FROM clusterAllReplicas(?, system.tables) WHERE database = ? AND name = ?"
		if err := db.QueryRowContext(ctx, q, env.Cluster, dbName(t, db), o).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s on %d replicas after ch2 is back (%v)", o, n, err)
		}
	}
	var rerr error
	for range 30 { // ch2 answers before it has caught up with the DDL queue
		if _, rerr = eng().Install(ctx); rerr == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if rerr != nil {
		t.Fatalf("re-run: %v", rerr)
	}
	st, err := eng().Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m := st.Modules[0]; !m.Installed || len(m.Applied) != 1 {
		t.Fatalf("status: installed %v, applied %d", m.Installed, len(m.Applied))
	}

	if _, err := db.ExecContext(ctx, "INSERT INTO src SELECT number FROM numbers(10)"); err != nil {
		t.Fatal(err)
	}
	name := dbName(t, db)
	for _, q := range []string{"SYSTEM REFRESH VIEW `" + name + "`.rmv", "SYSTEM WAIT VIEW `" + name + "`.rmv"} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]uint64{"SELECT sum(n) FROM agg": 10, "SELECT max(n) FROM out": 10} {
		var got uint64
		if err := db.QueryRowContext(ctx, q).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %d, want %d (%v)", q, got, want, err)
		}
	}
}

// stopHandler calls stop once, when the object is about to be created.
type stopHandler struct {
	object string
	stop   func()
	done   bool
}

func (h *stopHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *stopHandler) Handle(_ context.Context, r slog.Record) error {
	if h.done || r.Message != "schema object" {
		return nil
	}
	var object, outcome string
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "object":
			object = a.Value.String()
		case "outcome":
			outcome = a.Value.String()
		}

		return true
	})
	if object == h.object && outcome == "applying" {
		h.done = true
		h.stop()
	}

	return nil
}

func (h *stopHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *stopHandler) WithGroup(string) slog.Handler      { return h }

func run(t *testing.T, command string) {
	t.Helper()
	if out, err := exec.CommandContext(context.Background(), "sh", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
}

// objects are the objects of the database on the server of the connection.
func objects(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT name FROM system.tables WHERE database = currentDatabase()")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[n] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestDumpUnavailableReplica (docs/spec/CLI.md, "schema dump", cluster topology): with
// a replica of the cluster stopped, the catalog cannot be proved complete, and a full
// live dump fails instead of writing what the connected replica alone has.
func TestDumpUnavailableReplica(t *testing.T) {
	env := chtest.LoadEnv(t)
	compose := os.Getenv("MODHOUSE_TEST_COMPOSE")
	if !env.IsCluster() || compose == "" {
		t.Skip("needs the cluster of two and MODHOUSE_TEST_COMPOSE")
	}
	ctx := context.Background()
	db := chtest.Database(t, env)
	if _, err := db.ExecContext(ctx, env.SQL("CREATE TABLE t@on (id UInt64) ENGINE = MergeTree ORDER BY id")); err != nil {
		t.Fatal(err)
	}
	eng := testEngine(t, env, db, fstest.MapFS{"m/module.yaml": file("")})
	run(t, compose+" stop -t 1 ch2")
	t.Cleanup(func() { run(t, compose+" up -d --wait ch2") })
	d, err := eng.Dump(ctx, "m")
	if err == nil || d != nil {
		t.Fatalf("a dump with ch2 stopped: %v, %v", d, err)
	}
	t.Logf("dump with ch2 stopped: %v", err)
}
