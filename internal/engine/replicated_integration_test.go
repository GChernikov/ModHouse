//go:build integration

package engine_test

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// The replicated topology (docs/ROADMAP.md, M7): databases with engine Replicated on two
// shards of two replicas (docker/shards, MODHOUSE_TEST_TOPOLOGY=replicated); skipped
// elsewhere.

func replicatedEnv(t *testing.T) chtest.Env {
	t.Helper()
	env := chtest.LoadEnv(t)
	if !env.IsReplicated() {
		t.Skip("needs the replicated topology")
	}

	return env
}

// keeperCreatesIfNotExists reports whether the Keeper of the server has the feature flag
// a refreshable view in a Replicated database needs (on by default from 26.x; SERVER_FACTS,
// "A Replicated database on two shards").
func keeperCreatesIfNotExists(t *testing.T, env chtest.Env) bool {
	t.Helper()
	flags := chtest.Strings(t, chtest.Open(t, env), "SELECT arrayJoin(enabled_feature_flags) FROM system.zookeeper_connection")

	return slices.Contains(flags, "CREATE_IF_NOT_EXISTS")
}

// replicatedFS is module g: a table, a materialized view into a summing table, an
// APPEND refreshable view (when Keeper has the flag it needs) and a view, without ON
// CLUSTER and Keeper arguments; with country, also the migration that adds the column.
func replicatedFS(t *testing.T, env chtest.Env, country bool) fstest.MapFS {
	t.Helper()
	events := "CREATE TABLE IF NOT EXISTS events (id UInt64, at DateTime) ENGINE = @replicated(events) ORDER BY id"
	if country {
		events = "CREATE TABLE IF NOT EXISTS events (id UInt64, at DateTime, country String) " +
			"ENGINE = @replicated(events) ORDER BY id"
	}
	fsys := graphFS(env, map[string]string{
		"events.sql": events,
		"totals.sql": "CREATE TABLE IF NOT EXISTS totals (n UInt64) ENGINE = ReplicatedSummingMergeTree ORDER BY tuple()",
		"mv_totals.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv_totals TO totals AS " +
			"SELECT count() AS n FROM events",
		"snapshots.sql": "CREATE TABLE IF NOT EXISTS snapshots (n UInt64) ENGINE = @replicated(snapshots) ORDER BY n",
		"rmv_snapshots.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS rmv_snapshots REFRESH EVERY 1 HOUR APPEND " +
			"TO snapshots AS SELECT count() AS n FROM events",
		"v_events.sql": "CREATE VIEW IF NOT EXISTS v_events AS SELECT id FROM events",
	})
	if !keeperCreatesIfNotExists(t, env) {
		delete(fsys, "g/schema/rmv_snapshots.sql")
	}
	fsys["g/migrations/20260101000000_init.sql"] = file("-- +goose Up\nSELECT 1;\n")
	if country {
		fsys["g/migrations/20260201000000_country.sql"] = file("-- +goose Up\n" +
			"ALTER TABLE events ADD COLUMN IF NOT EXISTS country String;\n" +
			"-- +goose Down\nALTER TABLE events DROP COLUMN IF EXISTS country;\n")
	}

	return fsys
}

// onReplica connects to database name on replica i.
func onReplica(t *testing.T, env chtest.Env, i int, name string) *sql.DB {
	t.Helper()

	return chtest.Open(t, chtest.Env{DSN: env.ReplicaDSN(t, i, name)})
}

// executed counts the executed events of a version in the journal read on db.
func executed(t *testing.T, db *sql.DB, version int64) int {
	t.Helper()
	var n uint64
	if err := db.QueryRowContext(t.Context(), "SELECT count() FROM modhouse_versions "+
		"WHERE version = ? AND action = 'executed'", version).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return int(n)
}

// hasCountry reports whether events has the column country on db.
func hasCountry(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var n uint64
	if err := db.QueryRowContext(t.Context(), "SELECT count() FROM system.columns "+
		"WHERE database = currentDatabase() AND table = 'events' AND name = 'country'").Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n == 1
}

// TestReplicatedCycle: the commands from different shards of one Replicated database
// share one journal. The locks come from schema refresh (scratch databases of the same
// engine); install on replica 1 of shard 1, verify on shard 2, the migration on shard 2
// reaches every replica, rollback from the other replica of shard 1, then two installs
// at once from both shards execute it once.
func TestReplicatedCycle(t *testing.T) {
	env := replicatedEnv(t)
	dbEnv, db := chtest.NewDatabase(t, env)
	name := dbEnv.Database()
	v1 := shopLocks(t, env, replicatedFS(t, env, false))
	v2 := shopLocks(t, env, replicatedFS(t, env, true))
	replica := func(i int) *engine.Engine {
		t.Helper()

		return testEngine(t, env, onReplica(t, env, i, name), v2, engine.WithAllowRollback(true))
	}

	install(t, testEngine(t, env, db, v1))
	rep, err := testEngine(t, env, onReplica(t, env, 2, name), v1).Verify(t.Context())
	if err != nil || !rep.OK() {
		t.Fatalf("verify on shard 2: %+v, %v", rep, err)
	}

	install(t, replica(2))
	for i := range 4 {
		if !hasCountry(t, onReplica(t, env, i, name)) {
			t.Errorf("replica %d: no column country after the migration", i)
		}
	}
	if n := executed(t, onReplica(t, env, 3, name), 20260201000000); n != 1 {
		t.Fatalf("journal on replica 4: executed %d times", n)
	}

	if _, err := replica(1).Rollback(t.Context(), 0); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if hasCountry(t, onReplica(t, env, 3, name)) {
		t.Fatal("replica 4: column country after the rollback")
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for k, i := range []int{0, 3} {
		eng := replica(i)
		wg.Go(func() { _, errs[k] = eng.Install(t.Context()) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("concurrent installs: %v", err)
	}
	if n := executed(t, db, 20260201000000); n != 2 {
		t.Fatalf("executed %d times in all, want 2 (before and after the rollback)", n)
	}
	rep, err = replica(3).Verify(t.Context())
	if err != nil || !rep.OK() {
		t.Fatalf("verify on shard 2: %+v, %v", rep, err)
	}
}

// TestReplicatedRefusals: preflight refuses, before anything is applied, the cluster
// topology on a Replicated database, the replicated topology on another engine, a
// refreshable view without APPEND on two shards and Keeper arguments of a table.
func TestReplicatedRefusals(t *testing.T) {
	env := replicatedEnv(t)
	preflight := func(t *testing.T, db *sql.DB, fsys fstest.MapFS, want string, opts ...engine.Option) {
		t.Helper()
		err := testEngine(t, env, db, fsys, opts...).InstallScratch(t.Context())
		var pe *engine.PreflightError
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), want) {
			t.Fatalf("want a preflight error with %q, got %v", want, err)
		}
	}
	plain := fstest.MapFS{"g/schema/t.sql": file("CREATE TABLE IF NOT EXISTS t (k UInt64) ENGINE = ReplicatedMergeTree ORDER BY k")}

	t.Run("cluster topology", func(t *testing.T) {
		preflight(t, chtest.Database(t, env), fstest.MapFS{"g/schema/t.sql": file("CREATE TABLE IF NOT EXISTS t " +
			"ON CLUSTER '{cluster}' (k UInt64) ENGINE = ReplicatedMergeTree ORDER BY k")}, "set topology.mode: replicated",
			engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	})
	t.Run("not a Replicated database", func(t *testing.T) {
		atomic := chtest.Env{DSN: env.DSN, Topology: "cluster", Cluster: env.Cluster}
		preflight(t, chtest.Database(t, atomic), plain, "not Replicated")
	})
	t.Run("replace refreshable view", func(t *testing.T) {
		preflight(t, chtest.Database(t, env), fstest.MapFS{
			"g/schema/snap.sql": file("CREATE TABLE IF NOT EXISTS snap (n UInt64) ENGINE = ReplicatedMergeTree ORDER BY n"),
			"g/schema/rmv.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS rmv REFRESH EVERY 1 HOUR TO snap " +
				"AS SELECT 1 AS n"),
		}, "without APPEND in a Replicated database of 2 shards")
	})
	t.Run("refreshable view without the Keeper flag", func(t *testing.T) {
		if keeperCreatesIfNotExists(t, env) {
			t.Skip("Keeper has the flag create_if_not_exists (26.x)")
		}
		preflight(t, chtest.Database(t, env), fstest.MapFS{
			"g/schema/snap.sql": file("CREATE TABLE IF NOT EXISTS snap (n UInt64) ENGINE = ReplicatedMergeTree ORDER BY n"),
			"g/schema/rmv.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS rmv REFRESH EVERY 1 HOUR APPEND TO snap " +
				"AS SELECT 1 AS n"),
		}, "need the Keeper feature flag create_if_not_exists")
	})
	t.Run("Keeper arguments", func(t *testing.T) {
		preflight(t, chtest.Database(t, env), fstest.MapFS{"g/schema/t.sql": file("CREATE TABLE IF NOT EXISTS t " +
			"(k UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/tables/{shard}/t', '{replica}') ORDER BY k")},
			"with Keeper arguments")
	})
}
