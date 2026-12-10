//go:build integration

package engine

import (
	"context"
	"database/sql"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Establish the facts for a Replicated database before enabling its mode in
// independent refresh. Its DDL log and its table replication groups are two
// different identities. The caller owns both disposable database fixtures.
func TestIndependentSchemaReplicatedDatabaseFacts(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsReplicated() || env.Shards != 2 || env.Replicas() != 4 {
		t.Skip("two-shard Replicated database topology only")
	}
	ctx := t.Context()
	sourceEnv, a := chtest.NewDatabase(t, env)
	nodes := func(e chtest.Env) []*sql.DB {
		t.Helper()
		out := make([]*sql.DB, 0, env.Replicas())
		for i := range env.Replicas() {
			r := e
			r.DSN = env.ReplicaDSN(t, i, e.Database())
			out = append(out, chtest.Open(t, r))
		}
		return out
	}
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	checkDB := func(e chtest.Env, replicas []*sql.DB) {
		t.Helper()
		for _, db := range replicas {
			exec(db, "SYSTEM SYNC DATABASE REPLICA "+sqlfile.QuoteName(e.Database()))
			var definition string
			if err := db.QueryRowContext(ctx, "SHOW CREATE DATABASE "+sqlfile.QuoteName(e.Database())).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(definition, "/clickhouse/databases/"+e.Database()) {
				t.Fatal("unexpected database Keeper identity")
			}
			var configured, ready uint64
			err := db.QueryRowContext(ctx, "SELECT count(), countIf(is_active = 1 AND replication_lag = 0) FROM system.clusters WHERE cluster = currentDatabase()").Scan(&configured, &ready)
			if err != nil || configured != uint64(env.Replicas()) || ready != configured {
				t.Fatalf("database log not caught up: configured=%d ready=%d err=%v", configured, ready, err)
			}
			var ptr, maxPtr uint64
			if err := db.QueryRowContext(ctx, "SELECT log_ptr, max_log_ptr FROM system.database_replicas WHERE database = currentDatabase()").Scan(&ptr, &maxPtr); err != nil {
				t.Fatal(err)
			}
			t.Logf("database %s: log_ptr=%d max_log_ptr=%d", e.Database(), ptr, maxPtr)
		}
	}
	type identity struct{ path, uuid string }
	checkGroups := func(replicas []*sql.DB) map[string]identity {
		t.Helper()
		groups := make(map[string]identity)
		seen := make(map[string]bool)
		var commonUUID string
		for _, db := range replicas {
			var path, replica, shard, uuid string
			var count uint64
			err := db.QueryRowContext(ctx, "SELECT zookeeper_path, replica_name, getMacro('shard'), total_replicas FROM system.replicas WHERE database = currentDatabase() AND table = 'events'").Scan(&path, &replica, &shard, &count)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRowContext(ctx, "SELECT toString(uuid) FROM system.tables WHERE database = currentDatabase() AND name = 'events'").Scan(&uuid); err != nil {
				t.Fatal(err)
			}
			if count != 2 || uuid == "" || replica == "" || seen[replica] || (commonUUID != "" && commonUUID != uuid) {
				t.Fatal("unexpected table replication identity")
			}
			// This is the server default recorded by the existing corpus.
			if path != "/clickhouse/tables/"+uuid+"/"+shard {
				t.Fatalf("unexpected default replication path %q", path)
			}
			group := identity{path: path, uuid: uuid}
			if old, ok := groups[shard]; ok && old != group {
				t.Fatal("split shard group")
			}
			groups[shard], seen[replica], commonUUID = group, true, uuid
		}
		if len(groups) != env.Shards {
			t.Fatal("missing shard groups")
		}
		return groups
	}
	exec(a, "CREATE TABLE events (id UInt64) ENGINE = ReplicatedMergeTree ORDER BY id")
	exec(a, "ALTER TABLE events ADD COLUMN tag String")
	source := nodes(sourceEnv)
	checkDB(sourceEnv, source)
	sourceGroups := checkGroups(source)
	exec(source[0], "INSERT INTO events VALUES (11, 'source')")
	exec(source[2], "INSERT INTO events VALUES (22, 'source')")
	checkSourceRows := func() {
		t.Helper()
		for i, db := range source {
			exec(db, "SYSTEM SYNC REPLICA events")
			want := uint64(11)
			if i >= 2 {
				want = 22
			}
			if got := chtest.Scalar[uint64](t, db, "SELECT sum(id) FROM events"); got != want {
				t.Fatalf("source node %d: got %d want %d", i, got, want)
			}
		}
	}
	checkSourceRows()

	defaults, err := server.ReplicaDefaults(ctx, a, env.Cluster)
	if err != nil || len(defaults) != env.Replicas() {
		t.Fatalf("read replica defaults: %v %v", defaults, err)
	}
	for _, d := range defaults {
		if d.Path != "/clickhouse/tables/{uuid}/{shard}" || d.Name != "{replica}" {
			t.Fatalf("unexpected server defaults: %+v", d)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	topology := WithTopology(Topology{Cluster: "{cluster}", Replicated: true, InsertQuorum: 2})
	var targetEnv chtest.Env
	scratch := func(context.Context) (*sql.DB, func() error, error) {
		var b *sql.DB
		targetEnv, b = chtest.NewDatabase(t, env)
		return b, func() error { return nil }, nil
	}
	e, err := New(a, fsys, topology, WithDump(DumpConfig{ReplicatedArgs: ddl.OmitReplicatedArgs}), WithScratch(scratch))
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 {
		t.Fatal("expected one dumped table")
	}
	content := string(d.Files[0].Content)
	if strings.Contains(content, "ON CLUSTER") || strings.Contains(content, "ReplicatedMergeTree(") || !strings.Contains(content, "ReplicatedMergeTree") {
		t.Fatal("expected replicated database definition without explicit Keeper arguments or ON CLUSTER")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	var targetNodes []*sql.DB
	_, err = e.installStaged(ctx, staged, []*Dump{d}, func(target *Engine) error {
		if targetEnv.Database() == sourceEnv.Database() {
			t.Fatal("scratch database aliases source")
		}
		targetNodes = nodes(targetEnv)
		checkDB(targetEnv, targetNodes)
		for _, db := range targetNodes {
			tables, err := ddl.Tables(ctx, db)
			if err != nil || len(tables) != 0 {
				t.Fatalf("dirty scratch: %v %v", tables, err)
			}
		}
		return nil
	}, func(target *Engine, plan *Plan) error {
		checkDB(targetEnv, targetNodes)
		targetGroups := checkGroups(targetNodes)
		for _, s := range sourceGroups {
			for _, b := range targetGroups {
				if s.path == b.path || s.uuid == b.uuid {
					t.Fatal("source and target share table identity")
				}
			}
		}
		if err := target.CheckSchemaLock(ctx); err != nil {
			return err
		}
		for i, db := range targetNodes {
			report, err := Diff(ctx, source[i], db)
			if err != nil || !report.OK() || len(report.Unverified) != 0 {
				t.Fatalf("node %d catalog mismatch: %+v %v", i, report, err)
			}
			if n := chtest.Scalar[uint64](t, db, "SELECT count() FROM events"); n != 0 {
				t.Fatal("source data leaked into scratch")
			}
		}
		exec(targetNodes[0], "INSERT INTO events VALUES (33, 'scratch')")
		exec(targetNodes[1], "SYSTEM SYNC REPLICA events")
		if n := chtest.Scalar[uint64](t, targetNodes[1], "SELECT sum(id) FROM events"); n != 33 {
			t.Fatal("scratch group does not replicate")
		}
		if n := chtest.Scalar[uint64](t, targetNodes[2], "SELECT count() FROM events"); n != 0 {
			t.Fatal("scratch data crossed shards")
		}
		checkSourceRows()
		if err := target.proveOrder(ctx, plan, []*Dump{d}); err != nil {
			return err
		}
		checkDB(targetEnv, targetNodes)
		for _, db := range targetNodes {
			tables, err := ddl.Tables(ctx, db)
			if err != nil {
				return err
			}
			for _, table := range tables {
				if !DefaultStateTables().Has(table.Name) {
					t.Fatalf("reverse proof left %s", table.Name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	checkDB(sourceEnv, source)
	if !maps.Equal(sourceGroups, checkGroups(source)) {
		t.Fatal("source table identities changed")
	}
	checkSourceRows()
	t.Log("Replicated database dump/install/reverse proof: independent database logs and default UUID-scoped table groups; all four replicas verified")
}
