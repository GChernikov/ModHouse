//go:build integration

package state_test

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/state"
)

// config is the state configuration of the topology of env, tables v, r and l.
func config(env chtest.Env) state.Config {
	cfg := state.Config{
		Tables: state.Tables{Versions: "v", Repeatables: "r", Lock: "l"}, Engine: "MergeTree", AppliedBy: "test",
	}
	if env.IsCluster() {
		cfg.Cluster, cfg.InsertQuorum = env.Cluster, 2
		cfg.Engine = "ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/{table}', '{replica}')"
	}

	return cfg
}

// TestRepeatedEventsAreKept: the journal and the repeatables table get identical rows
// again (executed → rollback → executed with the same duration; checksum A → B → A).
// Replicated tables deduplicate an insert by the block as sent, before the
// event_at / applied_at defaults, so the store must disable insert deduplication.
func TestRepeatedEventsAreKept(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	st := state.New(db, config(env))
	ctx := t.Context()
	if err := st.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	ev := func(a state.Action) state.Event {
		return state.Event{Module: "shop", Version: 1, Action: a, File: "1_a.sql", Checksum: "c"}
	}
	for _, a := range []state.Action{state.Executed, state.Rollback, state.Executed} {
		if err := st.Record(ctx, ev(a)); err != nil {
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
// default (data_type_default_nullable, H9 server-config matrix): only alias is Nullable.
func TestEnsureUnderNullableProfile(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	dbEnv, _ := chtest.NewDatabase(t, env)
	db, err := sql.Open("clickhouse", dbEnv.DSN+"?data_type_default_nullable=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := state.New(db, config(env)).Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	var nullable uint64
	if err := db.QueryRowContext(t.Context(), "SELECT count() FROM system.columns WHERE database = currentDatabase() "+
		"AND type LIKE '%Nullable%' AND name != 'alias'").Scan(&nullable); err != nil || nullable != 0 {
		t.Fatalf("Nullable columns in the state tables: %d %v", nullable, err)
	}
}

// TestEnsureAddsMissingColumns: state tables of an older release (columns missing) get
// the columns of this one, and events are recorded and read back with them.
func TestEnsureAddsMissingColumns(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	st := state.New(db, config(env))
	ctx := t.Context()
	if err := st.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"ALTER TABLE v%s DROP COLUMN tool_version, DROP COLUMN duration_ms",
		"ALTER TABLE r%s DROP COLUMN tool_version",
	} {
		if _, err := db.ExecContext(ctx, fmt.Sprintf(q, env.OnCluster())); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Record(ctx, state.Event{
		Module: "shop", Version: 1, Action: state.Executed, File: "1_a.sql", Duration: 1500 * time.Millisecond,
		ToolVersion: "t1",
	}); err != nil {
		t.Fatal(err)
	}
	var ms uint64
	var tool string
	if err := db.QueryRowContext(ctx, "SELECT duration_ms, tool_version FROM v").Scan(&ms, &tool); err != nil ||
		ms != 1500 || tool != "t1" {
		t.Fatalf("duration_ms %d, tool_version %q: %v", ms, tool, err)
	}
	if err := st.RecordRepeatable(ctx, "shop", "v", "c"); err != nil {
		t.Fatal(err)
	}
}
