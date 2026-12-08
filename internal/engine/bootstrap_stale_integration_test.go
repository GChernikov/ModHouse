//go:build integration

package engine_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestBootstrapStaleLock: a module whose schema.lock includes migration 1 and not the
// later ones (schema refresh not run), installed into a fresh database. The bootstrap
// records only migration 1 and executes the later ones once the module is installed; a
// failed one stays pending, and a re-run applies the rest as pending migrations.
func TestBootstrapStaleLock(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	f := func(s string) *fstest.MapFile { return file(env.SQL(s)) }
	fsys := fstest.MapFS{
		"m/schema/t.sql":                       f("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	locked, err := one(testEngine(t, env, chtest.Database(t, env), fsys).RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	stale := maps.Clone(withDump(fsys, locked))
	stale["m/migrations/20260102000000_v.sql"] = f("ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8")
	stale["m/migrations/20260103000000_w.sql"] = file("SELECT throwIf(1)")
	db := chtest.Database(t, env)

	plan, err := testEngine(t, env, db, stale).Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testEngine(t, env, db, stale).Install(ctx); err == nil {
		t.Fatal("install with a failing migration succeeded")
	}
	steps := map[int64]engine.Step{}
	for _, mp := range plan.Modules {
		for _, m := range mp.Migrations {
			steps[m.Version] = m.Step
		}
	}
	want := map[int64]engine.Step{
		20260101000000: engine.StepRecord, 20260102000000: engine.StepExecute, 20260103000000: engine.StepExecute,
	}
	if !maps.Equal(steps, want) {
		t.Errorf("steps %v, want %v", steps, want)
	}
	columns := func() []string {
		return chtest.Strings(t, db, "SELECT name FROM system.columns WHERE database = currentDatabase() "+
			"AND table = 't' ORDER BY position")
	}
	if got := columns(); !slices.Equal(got, []string{"id", "v"}) {
		t.Errorf("columns %v, want [id v]", got)
	}
	status := func(eng *engine.Engine) (bool, map[int64]string, []int64) {
		st, err := eng.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		applied := map[int64]string{}
		pending := make([]int64, 0, len(st.Modules[0].Pending))
		for _, a := range st.Modules[0].Applied {
			applied[a.Version] = a.Event.Action
		}
		for _, p := range st.Modules[0].Pending {
			pending = append(pending, p.Version)
		}

		return st.Modules[0].Installed, applied, pending
	}
	installed, applied, pending := status(testEngine(t, env, db, stale))
	wantApplied := map[int64]string{20260101000000: "bootstrap", 20260102000000: "executed"}
	if !installed || !maps.Equal(applied, wantApplied) || !slices.Equal(pending, []int64{20260103000000}) {
		t.Errorf("after the failure: installed %v, applied %v, pending %v; want true, %v, [20260103000000]",
			installed, applied, pending, wantApplied)
	}

	stale["m/migrations/20260103000000_w.sql"] = f("ALTER TABLE t@on ADD COLUMN IF NOT EXISTS w UInt8")
	if _, err := testEngine(t, env, db, stale).Install(ctx); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	if got := columns(); !slices.Equal(got, []string{"id", "v", "w"}) {
		t.Errorf("columns after the re-run %v, want [id v w]", got)
	}
	installed, applied, pending = status(testEngine(t, env, db, stale))
	wantApplied[20260103000000] = "executed"
	if !installed || !maps.Equal(applied, wantApplied) || len(pending) > 0 {
		t.Errorf("after the re-run: installed %v, applied %v, pending %v; want true, %v, []",
			installed, applied, pending, wantApplied)
	}
}

// TestBootstrapStaleLockOwners: an object a migration the schema.lock does not include
// creates is the module's (Owners), as when the migration runs on an installed module.
func TestBootstrapStaleLockOwners(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	f := func(s string) *fstest.MapFile { return file(env.SQL(s)) }
	fsys := fstest.MapFS{
		"m/schema/t.sql":                       f("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	locked, err := one(testEngine(t, env, chtest.Database(t, env), fsys).RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	stale := maps.Clone(withDump(fsys, locked))
	stale["m/migrations/20260102000000_orders.sql"] = f("CREATE TABLE IF NOT EXISTS orders@on (id UInt64) " +
		"ENGINE = MergeTree ORDER BY id")
	owners := map[string]string{}
	if _, err := testEngine(t, env, chtest.Database(t, env), stale).Install(ctx, engine.Owners(owners)); err != nil {
		t.Fatal(err)
	}
	if owners["orders"] != "m" {
		t.Errorf("owners %v, want orders of m", owners)
	}
}

func TestBootstrapStaleLockNoop(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	fsys := fstest.MapFS{
		"m/schema/t.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id")),
	}
	locked, err := one(testEngine(t, env, chtest.Database(t, env), fsys).RefreshSchemas(ctx))
	if err != nil {
		t.Fatal(err)
	}
	stale := withDump(fsys, locked)
	stale["m/migrations/20260102000000_noop.sql"] = file("SELECT 1")
	eng := testEngine(t, env, chtest.Database(t, env), stale)
	if _, err := eng.Install(ctx); err != nil {
		t.Fatal(err)
	}
	var lockErr *engine.SchemaLockError
	err = eng.CheckSchemaLock(ctx)
	if !errors.As(err, &lockErr) || len(lockErr.Stale) != 1 || len(lockErr.Mismatched) != 0 {
		t.Fatalf("no-op must still be reported as stale: %v", err)
	}
}

func TestRefreshFromStaleHead(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	fsys := fstest.MapFS{
		"m/schema/t.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id")),
	}
	locked, err := one(testEngine(t, env, chtest.Database(t, env), fsys).RefreshSchemas(ctx))
	if err != nil {
		t.Fatal(err)
	}
	stale := withDump(fsys, locked)
	const mig = "m/migrations/20260102000000_v.sql"
	stale[mig] = file(env.SQL("ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8"))
	d, err := one(testEngine(t, env, chtest.Database(t, env), stale).RefreshSchemas(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if d.Lock.Migration != 20260102000000 || !strings.Contains(d.Lock.Objects["t"].DDL, "`v` UInt8") {
		t.Fatalf("stale migration lost: %+v", d.Lock)
	}
	stale[mig] = file(env.SQL("ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8 DEFAULT ${N}"))
	_, err = testEngine(t, env, chtest.Database(t, env), stale).RefreshSchemas(ctx)
	var unmodeled *engine.UnmodeledError
	if !errors.As(err, &unmodeled) {
		t.Fatalf("unmodeled stale migration: %v", err)
	}
}
