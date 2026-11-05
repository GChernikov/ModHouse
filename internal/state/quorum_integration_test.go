//go:build integration

package state

import (
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestInsertQuorumDefault: without a configured quorum, state writes use the number
// of replicas of the versions table.
func TestInsertQuorumDefault(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("needs cluster topology")
	}
	st := New(chtest.Database(t, env), Config{
		Tables:  Tables{Versions: "v", Repeatables: "r", Lock: "l"},
		Cluster: env.Cluster,
		Engine:  "ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')",
	})
	ctx := t.Context()
	if err := st.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if q, err := st.insertQuorum(ctx); err != nil || q != 2 {
		t.Fatalf("quorum %d %v, want 2 (replicas of the cluster)", q, err)
	}
	st.cfg.InsertQuorum = -1
	if q, err := st.insertQuorum(ctx); err != nil || q != 0 {
		t.Fatalf("quorum %d %v, want off", q, err)
	}
}
