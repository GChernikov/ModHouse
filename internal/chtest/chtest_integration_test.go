//go:build integration

package chtest_test

import (
	"context"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

func TestEnvironment(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Open(t, env)
	ctx := context.Background()

	var version string
	if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
		t.Fatalf("select version: %v", err)
	}
	t.Logf("ClickHouse %s, topology %s", version, env.Topology)

	if !env.IsCluster() {
		return
	}

	var replicas uint64
	err := db.QueryRowContext(ctx,
		"SELECT count() FROM system.clusters WHERE cluster = ?", env.Cluster).Scan(&replicas)
	if err != nil {
		t.Fatalf("query system.clusters: %v", err)
	}
	if replicas < 2 {
		t.Fatalf("cluster %q has %d replicas, want at least 2", env.Cluster, replicas)
	}

	var keeper uint64
	if err := db.QueryRowContext(ctx,
		"SELECT count() FROM system.zookeeper WHERE path = '/'").Scan(&keeper); err != nil {
		t.Fatalf("Keeper is not reachable: %v", err)
	}
}
