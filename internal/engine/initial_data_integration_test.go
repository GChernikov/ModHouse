//go:build integration

package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

func TestInitialData(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	src := chtest.Database(t, env)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	opt := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", InitialData: []string{"journal", "empty"}})
	if env.Shards > 1 {
		_, err := testEngine(t, env, src, fsys, opt,
			engine.WithTopology(engine.Topology{Cluster: env.Cluster, Replicated: env.IsReplicated()})).Dump(t.Context(), "m")
		if err == nil || !strings.Contains(err.Error(), "one shard") {
			t.Fatalf("unsupported topology: %v", err)
		}
		if !env.IsReplicated() {
			return
		}
		// The replicated CI environment has four nodes; exercise the supported
		// HA case on the configured single-shard subset as well.
		env.Cluster, env.Shards = "modhouse_ha", 1
		src = chtest.Database(t, env)
	}
	topology := engine.WithTopology(engine.Topology{})
	if env.IsCluster() || env.IsReplicated() {
		topology = engine.WithTopology(engine.Topology{Cluster: env.Cluster, Replicated: env.IsReplicated()})
	}
	if env.IsReplicated() {
		_, err := testEngine(t, env, src, fsys, opt, engine.WithTopology(engine.Topology{})).Dump(t.Context(), "m")
		if err == nil || !strings.Contains(err.Error(), "Replicated databases") {
			t.Fatalf("misconfigured Replicated source: %v", err)
		}
	}
	quorum := ""
	if env.IsCluster() || env.IsReplicated() {
		quorum = fmt.Sprintf(" SETTINGS insert_quorum = %d, async_insert = 0", env.Replicas())
	}
	ctx := t.Context()
	for _, stmt := range []string{
		"CREATE TABLE journal @on (id UInt64, value Nullable(String), n Decimal(18, 5), " +
			"at DateTime64(3, 'UTC')) ENGINE = @replicated(journal) ORDER BY id",
		"CREATE TABLE empty @on (id UInt64) ENGINE = @replicated(empty) ORDER BY id",
		"INSERT INTO journal" + quorum + ` VALUES
		(2, 'literal ${VALUE}; \'quote\' \\ slash\nnewline', -10.12345, '2026-01-01 00:00:00.123'),
		(1, NULL, 0.00000, '2025-01-01 00:00:00.000'),
		(1, NULL, 0.00000, '2025-01-01 00:00:00.000')`,
	} {
		if _, err := src.ExecContext(ctx, env.SQL(stmt)); err != nil {
			t.Fatal(err)
		}
	}
	eng := testEngine(t, env, src, fsys, opt, topology)
	if _, err := eng.Dump(ctx, "m", engine.Objects("journal")); err == nil {
		t.Fatal("partial data dump accepted")
	}
	d, err := eng.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	fsys = withDump(fsys, d)
	for _, f := range d.InitialData {
		fsys["m/initial_data/"+f.Path] = file(string(f.Content))
	}
	if len(d.InitialData) != 2 || !strings.Contains(string(fsys["m/initial_data/journal.sql"].Data), "${VALUE}") {
		t.Fatalf("data dump metadata: %v", d.InitialData)
	}
	for _, method := range []string{"install", "render"} {
		t.Run(method, func(t *testing.T) {
			dst := chtest.Database(t, env)
			target := testEngine(t, env, dst, fsys, opt, topology)
			if method == "install" {
				installInitialData(t, target)
			} else {
				res, err := target.Render(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := runRendered(t, env, res.SQL); err != nil {
					t.Fatal(err)
				}
			}
			want(t, "rows (including duplicates)", dataRows(t, dst), dataRows(t, src))
			want(t, "empty", chtest.Scalar[uint64](t, dst, "SELECT count() FROM empty"), uint64(0))
			if env.IsCluster() || env.IsReplicated() {
				from := "clusterAllReplicas('" + env.Cluster + "', currentDatabase(), journal)"
				want(t, "every replica has every row", chtest.Scalar[uint64](t, dst, "SELECT count() FROM "+from),
					uint64(3*env.Replicas()))
				want(t, "every replica empty", chtest.Scalar[uint64](t, dst,
					"SELECT count() FROM clusterAllReplicas('"+env.Cluster+"', currentDatabase(), empty)"), uint64(0))
			}
			diffOK(t, src, dst)
		})
	}
	if env.IsCluster() || env.IsReplicated() {
		t.Run("render-proof", func(t *testing.T) {
			dst := chtest.Database(t, env)
			res, err := testEngine(t, env, dst, fsys, opt, topology).Render(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			// Change one inserted value without changing the count or the proof.
			tampered := strings.Replace(res.SQL, "(1,", "(9,", 1)
			if tampered == res.SQL {
				t.Fatal("expected a row to change")
			}
			if err := runRendered(t, env, tampered); err == nil || !strings.Contains(err.Error(), "replica rows differ") {
				t.Fatalf("rendered SQL accepted wrong rows: %v", err)
			}
		})
	}
	// The data operation can fail after DDL. It must never report installed.
	bad := fsys["m/initial_data/journal.sql"]
	fsys["m/initial_data/journal.sql"] = file(strings.Replace(string(bad.Data), "(1,", "('bad',", 1))
	dst := chtest.Database(t, env)
	failed, err := testEngine(t, env, dst, fsys, opt, topology).InstallSchema(ctx)
	if err == nil || failed == nil || failed.Outcome != engine.SchemaIncomplete {
		t.Fatalf("failed insert: %+v %v", failed, err)
	}
	fsys["m/initial_data/journal.sql"] = bad

	// Broken snapshot must refuse before changing the empty target.
	delete(fsys, "m/initial_data/journal.sql")
	dst = chtest.Database(t, env)
	if _, err := testEngine(t, env, dst, fsys, opt, topology).InstallSchema(ctx); err == nil {
		t.Fatal("install accepted missing artifact")
	}
	want(t, "empty target after refusal", len(objectsOf(t, dst)), 0)
}

func dataRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return chtest.Strings(t, db, "SELECT formatRow('Values', id, value, n, at) AS row FROM journal ORDER BY row")
}

func installInitialData(t *testing.T, target *engine.Engine) {
	t.Helper()
	res, err := target.InstallSchema(t.Context())
	if err != nil || res.Outcome != engine.SchemaInstalled {
		t.Fatalf("install: %+v %v", res, err)
	}
	var notEmpty *engine.TargetNotEmptyError
	if _, err := target.InstallSchema(t.Context()); !errors.As(err, &notEmpty) {
		t.Fatalf("second install: %v", err)
	}
}

// The allowlist must never silently omit or truncate a selected table.
func TestInitialDataRefusals(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single-server initial data")
	}
	src := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE big (id UInt64) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO big SELECT number FROM numbers(10001)",
		"CREATE TABLE dependent (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE VIEW reader AS SELECT * FROM dependent",
	} {
		if _, err := src.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	for _, tc := range []struct{ name, reason string }{
		{"missing", "missing"}, {"big", "exceeds"}, {"dependent", "referenced"},
	} {
		opt := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", InitialData: []string{tc.name}})
		d, err := testEngine(t, env, src, fsys, opt).Dump(t.Context(), "m")
		if d != nil || err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("%s: dump %+v, error %v", tc.name, d, err)
		}
	}
}

// A lagging replica must not produce a successful snapshot, even when the
// connected replica can read a valid journal.
func TestInitialDataReplicaMismatch(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() || env.Shards != 1 {
		t.Skip("requires one shard with replicas")
	}
	src := chtest.Database(t, env)
	peerEnv := env
	peerEnv.DSN = env.ReplicaDSN(t, 1, dbName(t, src))
	peer := chtest.Open(t, peerEnv)
	execOK(t, src, env.SQL("CREATE TABLE journal @on (id UInt64) ENGINE = @replicated(journal) ORDER BY id"))
	execOK(t, peer, "SYSTEM STOP REPLICATION QUEUES journal")
	t.Cleanup(func() {
		_, _ = peer.ExecContext(context.WithoutCancel(t.Context()), "SYSTEM START REPLICATION QUEUES journal")
	})
	execOK(t, src, "INSERT INTO journal SETTINGS insert_quorum = 0, async_insert = 0 VALUES (1)")
	want(t, "lagging replica", chtest.Scalar[uint64](t, peer, "SELECT count() FROM journal"), uint64(0))
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	opt := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", InitialData: []string{"journal"}})
	d, err := testEngine(t, env, src, fsys, opt).Dump(t.Context(), "m")
	if d != nil || err == nil || !strings.Contains(err.Error(), "replica rows differ") {
		t.Fatalf("divergent journal: %v %v", d, err)
	}
}

func TestInitialDataReplicationGroup(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() || env.Shards != 1 {
		t.Skip("requires one shard with replicas")
	}
	for _, tc := range []struct{ storage, reason string }{
		{"MergeTree", "independent ReplicatedMergeTree"},
		{"ReplicatedMergeTree('/initial-data/{database}/{replica}/{uuid}', '{replica}')", "not one complete replication group"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			db := chtest.Database(t, env)
			execOK(t, db, env.SQL("CREATE TABLE journal @on (id UInt64) ENGINE = "+tc.storage+" ORDER BY id"))
			opt := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", InitialData: []string{"journal"}})
			d, err := testEngine(t, env, db, fstest.MapFS{"m/module.yaml": file("")}, opt).Dump(t.Context(), "m")
			if d != nil || err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("invalid replication group: %v %v", d, err)
			}
		})
	}
}
