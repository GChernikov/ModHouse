//go:build integration

package ddl_test

import (
	"context"
	"maps"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// Placement counts replicas per shard by the shard each replica finds itself in
// (system.clusters, is_local): clusterAllReplicas numbers the replicas, not the shards.
// docker/cluster has the same two servers as one shard of two replicas (modhouse) and
// as two shards of one replica (modhouse_shards).
func TestReplicaPlacementPerShard(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("cluster topology")
	}
	ctx := context.Background()
	db := chtest.Database(t, env)
	var shards uint64
	if err := db.QueryRowContext(ctx, "SELECT count() FROM system.clusters WHERE cluster = 'modhouse_shards'").
		Scan(&shards); err != nil || shards != 2 {
		t.Skipf("no cluster modhouse_shards of two shards (%d, %v)", shards, err)
	}
	var name string
	if err := db.QueryRowContext(ctx, "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE one (a UInt8) ENGINE = Memory",
		"CREATE TABLE every ON CLUSTER '" + env.Cluster + "' (a UInt8) ENGINE = Memory",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for cluster, want := range map[string]struct {
		shards    int
		one, each map[int]int
	}{
		env.Cluster:       {1, map[int]int{1: 1}, map[int]int{1: 2}},
		"modhouse_shards": {2, map[int]int{1: 1}, map[int]int{1: 1, 2: 1}},
	} {
		p, err := ddl.ReplicaPlacement(ctx, db, cluster, name)
		if err != nil {
			t.Fatal(err)
		}
		if p.Replicas != 2 || p.Shards != want.shards || !maps.Equal(p.PerShard["one"], want.one) ||
			!maps.Equal(p.PerShard["every"], want.each) || p.Hosts["one"] != 1 || p.Hosts["every"] != 2 {
			t.Errorf("%s: %+v", cluster, p)
		}
	}
}
