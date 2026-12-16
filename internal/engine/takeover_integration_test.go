//go:build integration

package engine_test

import (
	"database/sql"
	"maps"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// journalOf returns "module/version action" of the journal of db in event order.
func journalOf(t *testing.T, db *sql.DB) []string {
	t.Helper()

	return chtest.Strings(t, db, "SELECT concat(module, '/', toString(version), ' ', action) FROM modhouse_versions "+
		"ORDER BY event_at, module, version SETTINGS select_sequential_consistency = 1")
}

// TestNativeTakeover (docs/guides/MIGRATING.md): a database another tool brought to the
// baseline X is dumped, adopted at X, and from then on changed by migrations of ModHouse.
// The first migration is refreshed from the baseline, which has no migrations/; the
// adopted database gets only that migration, a new one the snapshot of HEAD and the
// journal of ModHouse; both then apply the next migration exactly once and stay alike.
func TestNativeTakeover(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	prod := chtest.Database(t, env)
	for _, s := range []string{
		"CREATE TABLE orders @on (id UInt64, amount Decimal(18, 2)) ENGINE = @replicated(orders) ORDER BY id",
		"CREATE VIEW orders_v @on AS SELECT id, amount FROM orders",
	} {
		execOK(t, prod, env.SQL(s))
	}

	// The baseline commit: the dump of X, no migration, boundary 0.
	d, err := testEngine(t, env, prod, fstest.MapFS{"m/module.yaml": file("")}).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "baseline boundary", d.Lock.Migration, int64(0))
	baseline := withDump(fstest.MapFS{"m/module.yaml": file("")}, d)
	plan, err := testEngine(t, env, prod, baseline).Adopt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want(t, "adopt", len(plan.Modules), 1)
	want(t, "journal after adopt", journalOf(t, prod), []string{"m/0 adopt"})

	// The first migration changes an object of the baseline; refresh from the baseline.
	const v1 = 20270101000000
	head := maps.Clone(baseline)
	head["m/migrations/20270101000000_status.sql"] = file(env.SQL(
		"ALTER TABLE orders @on ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new';\n" +
			"CREATE OR REPLACE VIEW orders_v @on AS SELECT id, amount, status FROM orders"))
	refresh := func(base, head fstest.MapFS) fstest.MapFS {
		t.Helper()
		r, err := one(testEngine(t, env, chtest.Database(t, env), head).RefreshSchemas(t.Context(),
			engine.BaseFS(base)))
		if err != nil {
			t.Fatalf("schema refresh: %v", explain(err))
		}

		return withDump(head, r)
	}
	head = refresh(baseline, head)
	lock, err := testEngine(t, env, prod, head).Load()
	if err != nil {
		t.Fatal(err)
	}
	want(t, "boundary of the first migration", lock.Module("m").Lock.Migration, int64(v1))

	// The adopted database applies the new migration only; a new one gets the snapshot.
	install(t, testEngine(t, env, prod, head))
	want(t, "journal of the adopted database", journalOf(t, prod)[1:], []string{"m/20270101000000 executed"})
	fresh := chtest.Database(t, env)
	install(t, testEngine(t, env, fresh, head))
	want(t, "journal of a new database", journalOf(t, fresh),
		[]string{"m/20270101000000 bootstrap", "m/0 bootstrap"})
	diffOK(t, prod, fresh)
	// Installed again, nothing runs.
	install(t, testEngine(t, env, prod, head))
	install(t, testEngine(t, env, fresh, head))
	want(t, "events of the adopted database", len(journalOf(t, prod)), 2)

	// The next migration: both apply it once.
	next := maps.Clone(head)
	next["m/migrations/20270201000000_note.sql"] = file(env.SQL(
		"ALTER TABLE orders @on ADD COLUMN IF NOT EXISTS note String DEFAULT ''"))
	next = refresh(head, next)
	for _, db := range []*sql.DB{prod, fresh} {
		install(t, testEngine(t, env, db, next))
		install(t, testEngine(t, env, db, next))
		events := journalOf(t, db)
		want(t, "the last event", events[len(events)-1], "m/20270201000000 executed")
		n := 0
		for _, e := range events {
			if e == "m/20270201000000 executed" {
				n++
			}
		}
		want(t, "runs of the next migration", n, 1)
	}
	diffOK(t, prod, fresh)
}
