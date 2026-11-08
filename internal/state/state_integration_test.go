//go:build integration

package state_test

import (
	"database/sql"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/state"
)

// TestRepeatedEventsAreKept: the journal and the repeatables table get identical rows
// again (executed → rollback → executed with the same duration; checksum A → B → A).
// Replicated tables deduplicate an insert by the block as sent, before the
// event_at / applied_at defaults, so the store must disable insert deduplication.
func TestRepeatedEventsAreKept(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	cfg := state.Config{
		Tables: state.Tables{Versions: "v", Repeatables: "r", Lock: "l"}, Engine: "MergeTree", AppliedBy: "test",
	}
	if env.IsCluster() {
		cfg.Cluster, cfg.InsertQuorum = env.Cluster, 2
		cfg.Engine = "ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')"
	}
	db := chtest.Database(t, env)
	st := state.New(db, cfg)
	ctx := t.Context()
	if err := st.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	ev := func(a state.Action) state.Event {
		return state.Event{Module: "shop", Version: 1, Action: a, File: "1_a.sql", Checksum: "c"}
	}
	for _, a := range []state.Action{state.Executed, state.Rollback, state.Executed} {
		if err := st.Record(ctx, db, ev(a)); err != nil {
			t.Fatal(err)
		}
	}
	j, err := st.Journal(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(j) != 3 || j[2].Action != state.Executed {
		t.Fatalf("journal %+v", j)
	}
	for _, c := range []string{"A", "B", "A"} {
		if err := st.RecordRepeatable(ctx, "shop", "v", c); err != nil {
			t.Fatal(err)
		}
	}
	r, err := st.Repeatables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := r[state.RepeatableKey{Module: "shop", Name: "v"}]; got != "A" {
		t.Fatalf("latest repeatable checksum %q, want A", got)
	}
}

// The state tables are created the same under a profile that makes columns Nullable by
// default (data_type_default_nullable, H9 server-config matrix).
func TestEnsureUnderNullableProfile(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	dbEnv, _ := chtest.NewDatabase(t, env)
	db, err := sql.Open("clickhouse", dbEnv.DSN+"?data_type_default_nullable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := state.Config{
		Tables: state.Tables{Versions: "v", Repeatables: "r", Lock: "l"}, Engine: "MergeTree", AppliedBy: "test",
	}
	if env.IsCluster() {
		cfg.Cluster = env.Cluster
		cfg.Engine = "ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')"
	}
	if err := state.New(db, cfg).Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	var nullable uint64
	if err := db.QueryRowContext(t.Context(), "SELECT count() FROM system.columns WHERE database = currentDatabase() "+
		"AND type LIKE '%Nullable%'").Scan(&nullable); err != nil || nullable != 0 {
		t.Fatalf("Nullable columns in the state tables: %d %v", nullable, err)
	}
}
