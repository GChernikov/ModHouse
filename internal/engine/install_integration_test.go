//go:build integration

package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// fixture builds modules for the topology under test: core (schema + migrations) and
// reports (migration-only, depends on core).
type fixture struct {
	env          chtest.Env
	db           *sql.DB
	fs           fstest.MapFS
	lockWritten  bool // schema.lock written (engine), or not wanted (withoutSchemaLock)
	noSchemaLock bool // rule schema_lock off
}

// withoutSchemaLock makes the fixture's engines run without schema.lock (rule schema_lock off),
// for tests of what fails before or instead of a schema refresh.
func (f *fixture) withoutSchemaLock() { f.lockWritten, f.noSchemaLock = true, true }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	env := chtest.LoadEnv(t)
	f := &fixture{env: env, db: chtest.Database(t, env)}
	f.fs = fstest.MapFS{
		"core/schema/01_table/users.sql": f.sql("CREATE TABLE IF NOT EXISTS users%s (id UInt64, name String) " +
			"ENGINE = MergeTree ORDER BY id"),
		"core/schema/03_view/users_v.sql": f.sql("CREATE OR REPLACE VIEW users_v%s AS SELECT id FROM users"),
		"core/schema/07_sink/users_sink.sql": f.sql("CREATE TABLE IF NOT EXISTS users_sink%s (id UInt64) " +
			"ENGINE = MergeTree ORDER BY id"),
		"core/migrations/20260101000000_users.sql": f.sql("CREATE TABLE IF NOT EXISTS users%s (id UInt64) " +
			"ENGINE = MergeTree ORDER BY id"),
		"core/migrations/20260102000000_name.sql": f.sql("ALTER TABLE users%s ADD COLUMN IF NOT EXISTS name String\n" +
			"-- +goose Down\nALTER TABLE users%[1]s DROP COLUMN IF EXISTS name"),
		"reports/module.yaml": file("depends_on: [core]\n"),
		"reports/migrations/20260103000000_daily.sql": f.sql("CREATE TABLE IF NOT EXISTS daily%s (d Date) " +
			"ENGINE = MergeTree ORDER BY d\n-- +goose Down\nDROP TABLE IF EXISTS daily%[1]s SYNC"),
	}

	return f
}

// sql formats a statement with ON CLUSTER in cluster topology.
func (f *fixture) sql(format string) *fstest.MapFile {
	return file(fmt.Sprintf(format, f.env.OnCluster()))
}

// createLockTable creates the lock as modhouse does, held by owner with a heartbeat age:
// a KeeperMap row on a cluster, the first generation of the lock on a single server.
func (f *fixture) createLockTable(t *testing.T, owner string, age time.Duration) {
	t.Helper()
	if !f.env.IsCluster() {
		f.exec(t, "CREATE TABLE modhouse_lock_g1 (at DateTime64(3) DEFAULT now64(3), released UInt8 DEFAULT 0) "+
			"ENGINE = MergeTree ORDER BY tuple() COMMENT '"+owner+"'")
		f.exec(t, fmt.Sprintf("INSERT INTO modhouse_lock_g1 (at) VALUES (now64(3) - INTERVAL %d SECOND)", int(age.Seconds())))

		return
	}
	db := dbName(t, f.db)
	f.exec(t, "CREATE TABLE modhouse_lock ON CLUSTER '{cluster}' (name String, owner String, "+
		"acquired_at DateTime64(3), heartbeat_at DateTime64(3)) ENGINE = KeeperMap('/modhouse/"+db+"') "+
		"PRIMARY KEY name")
	f.exec(t, fmt.Sprintf("INSERT INTO modhouse_lock VALUES ('migrate', '%s', now64(3), now64(3) - INTERVAL %d SECOND)",
		owner, int(age.Seconds())))
}

// releaseLockByHand releases the lock of createLockTable by the SQL of the playbook
// (docs/guides/MIGRATION_PLAYBOOK.md, "A lock left behind").
func (f *fixture) releaseLockByHand(t *testing.T) {
	t.Helper()
	if !f.env.IsCluster() {
		f.exec(t, "INSERT INTO modhouse_lock_g1 (released) VALUES (1)")

		return
	}
	f.exec(t, "ALTER TABLE modhouse_lock DELETE WHERE name = 'migrate'")
}

// engine connects an Engine to the fixture's database; the first call writes schema.lock
// of the modules with schema files (withLocks). The objects of 07_sink are tagged 07_sink by their folder.
func (f *fixture) engine(t *testing.T, opts ...engine.Option) *engine.Engine {
	t.Helper()
	if !f.lockWritten {
		f.lockWritten = true
		f.fs = withLocks(t, f.env, f.fs, func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
			return f.engineOn(t, db, fsys, opts...)
		})
	}

	return f.engineOn(t, f.db, f.fs, opts...)
}

func (f *fixture) engineOn(t *testing.T, db *sql.DB, fsys fstest.MapFS, opts ...engine.Option) *engine.Engine {
	t.Helper()
	base := []engine.Option{
		engine.WithAllowRollback(true), engine.WithAppliedBy("test"),
		scratchDatabases(t, f.env),
	}
	if f.env.IsCluster() {
		base = append(base, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	}
	if f.noSchemaLock {
		base = append(base, engine.SkipProjectErrors("schema_lock"))
	}
	eng, err := engine.New(db, fsys, append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return eng
}

// events returns "module/version action" of the journal in event order.
func (f *fixture) events(t *testing.T) []string {
	t.Helper()
	rows, err := f.db.QueryContext(t.Context(), "SELECT module, version, action FROM modhouse_versions "+
		"ORDER BY event_at, module, version SETTINGS select_sequential_consistency = 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var (
			m string
			v int64
			a string
		)
		if err := rows.Scan(&m, &v, &a); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s/%d %s", m, v, a))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

func (f *fixture) tables(t *testing.T) []string {
	t.Helper()

	return chtest.Strings(t, f.db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
		"AND name NOT LIKE 'modhouse_%' ORDER BY name")
}

func (f *fixture) exec(t *testing.T, q string) {
	t.Helper()
	if _, err := f.db.ExecContext(t.Context(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func (f *fixture) usersHas(t *testing.T, column string) bool {
	t.Helper()

	return chtest.Scalar[uint64](t, f.db, "SELECT count() FROM system.columns WHERE database = currentDatabase() "+
		"AND table = 'users' AND name = ?", column) > 0
}

// lockFromDB writes schema.lock of module, generated from its objects in the database
// (other objects of the database left out).
func (f *fixture) lockFromDB(t *testing.T, module string) {
	t.Helper()
	d, err := f.engine(t).Dump(context.Background(), module)
	if err != nil {
		t.Fatalf("dump %s: %v", module, err)
	}
	for name, o := range d.Lock.Objects {
		if f.fs[module+"/schema/"+o.File] == nil {
			delete(d.Lock.Objects, name)
		}
	}
	f.fs[module+"/schema.lock"] = file(string(d.Lock.Marshal()))
}

func install(t *testing.T, eng *engine.Engine, opts ...engine.RunOption) *engine.Plan {
	t.Helper()
	plan, err := eng.Install(context.Background(), opts...)
	if err != nil {
		t.Fatalf("install: %v", err)
	}

	return plan
}

func want[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func TestInstallFreshThenNoop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	eng := f.engine(t)

	plan := install(t, eng)
	want(t, "mode", plan.Mode, engine.ModeFresh)
	want(t, "tables", f.tables(t), []string{"daily", "users", "users_sink", "users_v"})
	// core is installed (version 0) after the tail of the run.
	want(t, "events", f.events(t), []string{
		"core/20260101000000 bootstrap", "core/20260102000000 bootstrap",
		"reports/0 bootstrap", "reports/20260103000000 executed", "core/0 bootstrap",
	})

	again := install(t, eng)
	if !again.Empty() || again.Mode != engine.ModeManaged {
		t.Fatalf("second install is not a no-op: %+v", again)
	}
	want(t, "events after re-run", len(f.events(t)), 5)
}

// The statements run are those validation sees (the lexer): a ; at the end of a line in a
// // or # comment, a /* */ comment or a multi-line literal does not end the statement,
// and two statements on a line run as two (docs/research/SERVER_FACTS.md, A3).
func TestStatementsAsTheLexerSplitsThem(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs["reports/migrations/20260104000000_comments.sql"] = f.sql(
		"CREATE TABLE IF NOT EXISTS c1%s (a UInt8) // don't end here;\n" +
			"ENGINE = MergeTree ORDER BY a; CREATE TABLE IF NOT EXISTS c2%[1]s (a UInt8) ENGINE = Memory COMMENT 'x;\n" +
			"y'; # two on a line;\n" +
			"/* a block;\n   comment */ CREATE TABLE IF NOT EXISTS c3%[1]s (a UInt8) ENGINE = Memory\n")
	install(t, f.engine(t))
	want(t, "tables", f.tables(t), []string{"c1", "c2", "c3", "daily", "users", "users_sink", "users_v"})
	var engine, comment string
	if err := f.db.QueryRowContext(t.Context(), "SELECT (SELECT engine FROM system.tables WHERE database = "+
		"currentDatabase() AND name = 'c1'), (SELECT comment FROM system.tables WHERE database = currentDatabase() "+
		"AND name = 'c2')").Scan(&engine, &comment); err != nil {
		t.Fatal(err)
	}
	want(t, "engine of c1", engine, "MergeTree")
	want(t, "comment of c2", comment, "x;\ny")
}

// The facts of the rules file_encoding and empty_migration (warnings, not project
// errors): a migration with no statement in Up is journaled as executed, and the server
// executes a statement with invalid UTF-8 in a literal and stores its bytes.
func TestMigrationsTheFileRulesWarnOf(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs["reports/migrations/20260104000000_empty.sql"] = file("-- +modhouse up\n-- nothing yet\n")
	f.fs["reports/migrations/20260105000000_latin1.sql"] = f.sql(
		"CREATE TABLE IF NOT EXISTS latin1%s (a String) ENGINE = Memory COMMENT 'caf\xe9'")
	install(t, f.engine(t))
	events := f.events(t)
	for _, e := range []string{"reports/20260104000000 executed", "reports/20260105000000 executed"} {
		if !slices.Contains(events, e) {
			t.Errorf("no event %q in %v", e, events)
		}
	}
	want(t, "comment of latin1", chtest.Scalar[string](t, f.db, "SELECT hex(comment) FROM system.tables "+
		"WHERE database = currentDatabase() AND name = 'latin1'"), "636166E9")
}

func TestInstallSkipTagAndDryRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	eng := f.engine(t)

	plan, err := eng.Install(t.Context(), engine.DryRun())
	if err != nil {
		t.Fatal(err)
	}
	if plan.Modules[0].Schema[0].SQL == "" {
		t.Fatal("dry run plan has no SQL")
	}
	want(t, "tables after dry run", len(f.tables(t)), 0)

	install(t, eng, engine.SkipTags("07_sink"), engine.Modules("core"))
	want(t, "tables", f.tables(t), []string{"users", "users_v"})
}

func TestManagedUpgradeEditedAndOutOfOrder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))

	f.fs["core/migrations/20260104000000_email.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS email String")
	plan := install(t, f.engine(t))
	want(t, "migrations", len(plan.Modules[0].Migrations), 1)
	if !f.usersHas(t, "email") {
		t.Fatal("email column missing")
	}
	want(t, "last event", f.events(t)[5], "core/20260104000000 executed")

	f.fs["core/migrations/20260103500000_late.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS late UInt8")
	_, err := f.engine(t).Install(t.Context())
	var ooo *engine.OutOfOrderError
	if !errors.As(err, &ooo) || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("want OutOfOrderError, got %v", err)
	}
	install(t, f.engine(t), engine.AllowOutOfOrder())
	if !f.usersHas(t, "late") {
		t.Fatal("late column missing")
	}

	f.fs["core/migrations/20260104000000_email.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS email LowCardinality(String)")
	_, err = f.engine(t).Install(t.Context())
	var edited *engine.EditedMigrationError
	if !errors.As(err, &edited) {
		t.Fatalf("want EditedMigrationError, got %v", err)
	}
	want(t, "edited", edited.Paths, []string{"core/migrations/20260104000000_email.sql"})
}

// install --to (docs/spec/CLI.md, "install"): the pending migrations of the selected
// modules up to the target run, the later ones stay pending and are not out of order; the
// verification leaves out the objects a later migration creates; a target reached is a
// no-op; the refusals come before any change.
func TestInstallTo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	refused := func(t *testing.T, to int64, code string) error {
		t.Helper()
		before := f.events(t)
		_, err := f.engine(t).Install(t.Context(), engine.To(to))
		if errcode.Code(err) != code {
			t.Fatalf("install --to %d: want %s, got %v", to, code, err)
		}
		want(t, "events after a refusal", f.events(t), before)

		return err
	}
	_, err := f.engine(t).Install(t.Context(), engine.To(20260101000000))
	var target *engine.TargetError
	if !errors.As(err, &target) || !target.Fresh {
		t.Fatalf("fresh database: want TargetError, got %v", err)
	}
	want(t, "tables after the refusal", len(f.tables(t)), 0)

	install(t, f.engine(t))
	const later = "CREATE TABLE IF NOT EXISTS later%s (id UInt64) ENGINE = MergeTree ORDER BY id"
	f.fs["core/schema/01_table/later.sql"] = f.sql(later)
	f.fs["core/migrations/20260104000000_email.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS email String")
	f.fs["reports/migrations/20260105000000_weekly.sql"] = f.sql(
		"CREATE TABLE IF NOT EXISTS weekly%s (d Date) ENGINE = MergeTree ORDER BY d")
	f.fs["core/migrations/20260106000000_later.sql"] = f.sql(later)
	f.lockWritten = false

	_ = refused(t, 20260199000000, "usage")

	plan, err := f.engine(t).Plan(t.Context(), engine.To(20260105000000))
	if err != nil {
		t.Fatal(err)
	}
	want(t, "planned", fmt.Sprint(len(plan.Modules[0].Migrations), plan.Modules[0].AfterTarget,
		len(plan.Modules[1].Migrations), plan.To), "1 1 1 20260105000000")

	// later is missing until 20260106000000 runs: the verification does not report it.
	plan = install(t, f.engine(t), engine.To(20260104000000))
	want(t, "after target, partly verified", fmt.Sprint(plan.AfterTarget(), plan.PartlyVerified), "2 true")
	want(t, "tables", f.tables(t), []string{"daily", "users", "users_sink", "users_v"})
	if !f.usersHas(t, "email") {
		t.Fatal("email column missing")
	}
	if again := install(t, f.engine(t), engine.To(20260104000000)); !again.Empty() {
		t.Fatalf("a target reached is not a no-op: %+v", again)
	}

	install(t, f.engine(t), engine.To(20260105000000))
	plan = install(t, f.engine(t), engine.To(20260106000000))
	want(t, "the last target, fully verified", fmt.Sprint(plan.AfterTarget(), plan.PartlyVerified), "0 false")
	want(t, "events", f.events(t)[5:], []string{
		"core/20260104000000 executed", "reports/20260105000000 executed", "core/20260106000000 executed",
	})

	err = refused(t, 20260104000000, "target_refused")
	if !errors.As(err, &target) || target.Module != "core" || target.Latest != 20260106000000 {
		t.Fatalf("past the target: %v", err)
	}

	// A pending migration after the target, older than the latest applied one of its
	// module, does not run and is not out of order.
	f.fs["core/migrations/20260105500000_late.sql"] = f.sql("ALTER TABLE users%s ADD COLUMN IF NOT EXISTS late UInt8")
	f.fs["reports/migrations/20260105200000_monthly.sql"] = f.sql(
		"CREATE TABLE IF NOT EXISTS monthly%s (d Date) ENGINE = MergeTree ORDER BY d")
	plan = install(t, f.engine(t), engine.To(20260105200000))
	want(t, "after target", plan.Modules[0].AfterTarget, 1)
	if f.usersHas(t, "late") || !slices.Contains(f.tables(t), "monthly") {
		t.Fatalf("late ran or monthly did not: %v", f.tables(t))
	}

	f.fs["extra/migrations/20260107000000_x.sql"] = f.sql(
		"CREATE TABLE IF NOT EXISTS x%s (id UInt64) ENGINE = MergeTree ORDER BY id")
	err = refused(t, 20260107000000, "target_refused")
	if !errors.As(err, &target) || fmt.Sprint(target.NotInstalled, target.Installed) != "[extra] [core reports]" {
		t.Fatalf("a module not installed: %v", err)
	}
}

func TestFailedMigrationIsRetried(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))

	f.fs["core/migrations/20260105000000_bad.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS ok UInt8;\nSELECT no_such_function('${SECRET}')")
	secret := engine.WithVars(engine.Vars{"SECRET": "s3cr3t-value"})
	_, ierr := f.engine(t, secret).Install(t.Context())
	if ierr == nil {
		t.Fatal("bad migration applied")
	}
	var msg string
	if err := f.db.QueryRowContext(t.Context(), "SELECT error FROM modhouse_versions WHERE action = 'failed' "+
		"SETTINGS select_sequential_consistency = 1").Scan(&msg); err != nil {
		t.Fatal(err)
	}
	// The server repeats the statement; the value of the variable is hidden in the
	// journal and in the error.
	for _, m := range []string{msg, ierr.Error()} {
		if !strings.Contains(m, "no_such_function") || !strings.Contains(m, "${SECRET}") ||
			strings.Contains(m, "s3cr3t") {
			t.Fatalf("failed event error %q", m)
		}
	}

	f.fs["core/migrations/20260105000000_bad.sql"] = f.sql("ALTER TABLE users%s ADD COLUMN IF NOT EXISTS ok UInt8")
	install(t, f.engine(t, secret))
	events := f.events(t)
	want(t, "last events", events[len(events)-2:], []string{
		"core/20260105000000 failed", "core/20260105000000 executed",
	})
}

func TestUnmanagedGuardAndAdopt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// Another migrator created the schema.
	for _, p := range []string{
		"core/schema/01_table/users.sql", "core/schema/03_view/users_v.sql", "core/schema/07_sink/users_sink.sql",
	} {
		f.exec(t, string(f.fs[p].Data))
	}
	f.exec(t, "CREATE TABLE legacy (v String) ENGINE = MergeTree ORDER BY v")
	f.exec(t, "INSERT INTO legacy VALUES ('X1')")
	core := engine.Modules("core")

	_, err := f.engine(t).Install(t.Context(), core)
	var unmanaged *engine.UnmanagedSchemaError
	if !errors.As(err, &unmanaged) {
		t.Fatalf("want UnmanagedSchemaError, got %v", err)
	}

	// The baseline has no migration: with them, adopt is refused before any query.
	var notAdoptable *engine.NotAdoptableError
	_, err = f.engine(t).Adopt(t.Context(), core)
	if !errors.As(err, &notAdoptable) || !slices.Equal(notAdoptable.Migrations, []string{"core"}) {
		t.Fatalf("want NotAdoptableError for the migrations of core, got %v", err)
	}
	for p := range f.fs {
		if strings.HasPrefix(p, "core/migrations/") {
			delete(f.fs, p)
		}
	}

	delete(f.fs, "core/schema.lock")
	_, err = f.engine(t).Adopt(t.Context(), core)
	var invalid *engine.ValidationError
	if !errors.As(err, &invalid) || invalid.Violations[0].Rule != "schema_lock" {
		t.Fatalf("want a schema_lock violation without lock, got %v", err)
	}
	f.lockFromDB(t, "core")
	var lockErr *engine.SchemaLockError
	f.exec(t, "ALTER TABLE users ADD COLUMN extra UInt8")
	_, err = f.engine(t).Adopt(t.Context(), core)
	if !errors.As(err, &lockErr) || !slices.Equal(lockErr.Mismatched, []string{"core/users"}) || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("want SchemaLockError for users, got %v", err)
	}
	// The mismatch is shown as a diff of the canonical DDL.
	if !strings.Contains(err.Error(), "core/users (- schema.lock, + live):") ||
		!strings.Contains(err.Error(), "+     `extra` UInt8") {
		t.Fatalf("want a diff with the added column, got %v", err)
	}
	f.exec(t, "ALTER TABLE users DROP COLUMN extra")

	failing := engine.WithAdopt(engine.AdoptConfig{Preconditions: []engine.Precondition{
		{Name: "legacy reached X2", Query: "SELECT max(v) >= 'X2' FROM legacy"},
	}})
	_, err = f.engine(t, failing).Adopt(t.Context(), core)
	var pre *engine.PreconditionError
	if !errors.As(err, &pre) {
		t.Fatalf("want PreconditionError, got %v", err)
	}

	_, err = f.engine(t).Adopt(t.Context()) // reports has no schema/
	if !errors.As(err, &notAdoptable) {
		t.Fatalf("want NotAdoptableError, got %v", err)
	}

	// An empty module (e.g. an integration without objects yet) has nothing to compare
	// and is adopted along.
	f.fs["empty/module.yaml"] = &fstest.MapFile{Data: []byte("depends_on: [core]\n")}
	holds := engine.WithAdopt(engine.AdoptConfig{Preconditions: []engine.Precondition{
		{Name: "legacy reached X1", Query: "SELECT max(v) >= 'X1' FROM legacy"},
	}})
	both := engine.Modules("core", "empty")
	plan, err := f.engine(t, holds).Adopt(t.Context(), both)
	if err != nil || !plan.Adopt {
		t.Fatalf("adopt: %+v %v", plan, err)
	}
	want(t, "events", f.events(t), []string{"core/0 adopt", "empty/0 adopt"})
	// Again: the modules adopted are left as they are, nothing is written.
	if _, err := f.engine(t, holds).Adopt(t.Context(), both); err != nil {
		t.Fatal(err)
	}
	want(t, "events after a second adopt", len(f.events(t)), 2)

	// reports is bootstrapped normally now that the database is managed.
	install(t, f.engine(t))
	want(t, "tables", slices.Contains(f.tables(t), "daily"), true)
}

func TestAdoptMissingObjects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for p := range f.fs {
		if strings.HasPrefix(p, "core/migrations/") {
			delete(f.fs, p)
		}
	}
	f.exec(t, string(f.fs["core/schema/01_table/users.sql"].Data))
	_, err := f.engine(t).Adopt(t.Context(), engine.Modules("core"))
	var missing *engine.MissingObjectsError
	if !errors.As(err, &missing) {
		t.Fatalf("want MissingObjectsError, got %v", err)
	}
	want(t, "missing", missing.Objects, []string{"core/users_v", "core/users_sink"})
}

func TestRollbackAndReapply(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))
	ctx := t.Context()

	if _, err := f.engine(t, engine.WithAllowRollback(false)).Rollback(ctx, 0); !errors.Is(err,
		engine.ErrRollbackNotAllowed) {
		t.Fatalf("want ErrRollbackNotAllowed, got %v", err)
	}

	// Without a version: the most recently applied migration (reports/daily).
	plan, err := f.engine(t).Rollback(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	want(t, "rolled back", plan.Steps[0].File, "20260103000000_daily.sql")
	if slices.Contains(f.tables(t), "daily") {
		t.Fatal("daily still exists")
	}
	install(t, f.engine(t)) // pending again
	if !slices.Contains(f.tables(t), "daily") {
		t.Fatal("daily not re-applied")
	}

	// A version without Down stops the rollback before anything runs.
	f.fs["reports/migrations/20260104000000_kept.sql"] = f.sql("CREATE TABLE IF NOT EXISTS kept%s (d Date) " +
		"ENGINE = MergeTree ORDER BY d")
	install(t, f.engine(t))
	_, err = f.engine(t).Rollback(ctx, 20260102000000)
	var noDown *engine.NoDownError
	if !errors.As(err, &noDown) || !slices.Equal(noDown.Versions, []string{"reports/20260104000000_kept.sql"}) {
		t.Fatalf("want NoDownError, got %v", err)
	}
	if !slices.Contains(f.tables(t), "daily") {
		t.Fatal("daily rolled back by a refused rollback")
	}

	f.fs["core/migrations/20260102000000_name.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS name2 String\n" +
			"-- +goose Down\nALTER TABLE users%[1]s DROP COLUMN IF EXISTS name2")
	if _, err := f.engine(t).Reapply(ctx, 20260102000000); err != nil {
		t.Fatal(err)
	}
	if f.usersHas(t, "name") || !f.usersHas(t, "name2") {
		t.Fatal("reapply did not run Down of the applied content and Up of the new file")
	}
	events := f.events(t)
	want(t, "reapply events", events[len(events)-2:], []string{
		"core/20260102000000 rollback", "core/20260102000000 reapply",
	})
	if p := install(t, f.engine(t)); !p.Empty() {
		t.Fatalf("install after reapply is not a no-op: %+v", p)
	}
}

// rollback --to (docs/spec/CLI.md, "rollback"): every applied version newer than the
// target, newest first, in every module; --module selects the module and the modules
// that depend on it; the target stays applied; nothing newer is a no-op.
func TestRollbackTo(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))
	f.fs["core/migrations/20260104000000_email.sql"] = f.sql("ALTER TABLE users%s ADD COLUMN IF NOT EXISTS email " +
		"String\n-- +modhouse down\nALTER TABLE users%[1]s DROP COLUMN IF EXISTS email")
	f.fs["reports/migrations/20260105000000_weekly.sql"] = f.sql("CREATE TABLE IF NOT EXISTS weekly%s (d Date) " +
		"ENGINE = MergeTree ORDER BY d\n-- +modhouse down\nDROP TABLE IF EXISTS weekly%[1]s SYNC")
	install(t, f.engine(t))
	steps := func(t *testing.T, to int64, opts ...engine.RunOption) []string {
		t.Helper()
		p, err := f.engine(t).Rollback(t.Context(), to, opts...)
		if err != nil {
			t.Fatalf("rollback --to %d: %v", to, err)
		}
		out := make([]string, 0, len(p.Steps))
		for _, s := range p.Steps {
			out = append(out, s.Module+"/"+s.File)
		}

		return out
	}

	want(t, "every module", steps(t, 20260103000000, engine.DryRun()),
		[]string{"reports/20260105000000_weekly.sql", "core/20260104000000_email.sql"})
	want(t, "core and what depends on it", steps(t, 20260104000000, engine.Modules("core")),
		[]string{"reports/20260105000000_weekly.sql"})
	if slices.Contains(f.tables(t), "weekly") || !f.usersHas(t, "email") {
		t.Fatalf("weekly not rolled back or email rolled back: %v", f.tables(t))
	}
	want(t, "nothing newer", steps(t, 20260105000000), []string{})
	want(t, "reports only", steps(t, 20260103000000, engine.Modules("reports")), []string{})
	want(t, "the rest", steps(t, 20260103000000), []string{"core/20260104000000_email.sql"})
	if f.usersHas(t, "email") {
		t.Fatal("email not rolled back")
	}
}

// TestRollbackLatestAfterBootstrap: a bootstrap records the migrations of a module at
// one time; the latest applied, the one rollback without --to takes, is the highest
// version, not an older one under it.
func TestRollbackLatestAfterBootstrap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t), engine.Modules("core"))
	p, err := f.engine(t).Rollback(t.Context(), 0, engine.DryRun())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || p.Steps[0].File != "20260102000000_name.sql" {
		t.Fatalf("steps %+v", p.Steps)
	}
}

// TestBootstrapOverChangedObjects: a module renamed with a new migration in one release
// counts as new, and its bootstrap would record the migration without running it: the
// run stops before any statement, names the objects that differ from schema.lock and the
// installed module of the journal without files. A bootstrap over objects that match the
// lock (an interrupted bootstrap run again) and the removal of a module, also next to a
// new module, pass.
func TestBootstrapOverChangedObjects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))
	events := f.events(t)

	renamed := fstest.MapFS{}
	for p, mf := range f.fs {
		if after, ok := strings.CutPrefix(p, "core/"); ok {
			p = "core2/" + after
		}
		renamed[p] = mf
	}
	delete(renamed, "core2/schema.lock")
	renamed["reports/module.yaml"] = file("depends_on: [core2]\n")
	renamed["core2/schema/01_table/users.sql"] = f.sql("CREATE TABLE IF NOT EXISTS users%s " +
		"(id UInt64, name String, age UInt8) ENGINE = MergeTree ORDER BY id")
	renamed["core2/migrations/20260105000000_age.sql"] = f.sql(
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS age UInt8")
	f.fs, f.lockWritten = renamed, false
	_, err := f.engine(t).Install(t.Context())
	var over *engine.BootstrapOverError
	if !errors.As(err, &over) || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("want BootstrapOverError, got %v", err)
	}
	want(t, "differing", over.Lock.Mismatched, []string{"core2/users"})
	want(t, "modules without files", over.Unknown, []string{"core"})
	want(t, "events", f.events(t), events)
	if f.usersHas(t, "age") {
		t.Fatal("a statement ran")
	}

	// Another release: reports removed, a module added whose table exists as its lock
	// says (left by an interrupted bootstrap).
	g := newFixture(t)
	install(t, g.engine(t))
	delete(g.fs, "reports/module.yaml")
	delete(g.fs, "reports/migrations/20260103000000_daily.sql")
	g.fs["extra/module.yaml"] = file("depends_on: [core]\n")
	g.fs["extra/schema/extra_t.sql"] = g.sql("CREATE TABLE IF NOT EXISTS extra_t%s (id UInt64) " +
		"ENGINE = MergeTree ORDER BY id")
	g.lockWritten = false
	g.exec(t, string(g.fs["extra/schema/extra_t.sql"].Data))
	if p := install(t, g.engine(t)); p.Modules[len(p.Modules)-1].Action != engine.ActionBootstrap {
		t.Fatalf("extra not bootstrapped: %+v", p.Modules)
	}
}

// TestCosmeticEdit: comments, whitespace and the family of the markers of an applied
// migration may change: install goes on, status does not report it, and reapply refuses
// it (its Down would drop the table and its rows for nothing). A change of one token is
// still an edit.
func TestCosmeticEdit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))
	ctx := t.Context()
	f.exec(t, "INSERT INTO daily VALUES ('2026-01-01')")
	const daily = "reports/migrations/20260103000000_daily.sql"
	f.fs[daily] = f.sql("-- The daily table.\n-- +modhouse up\nCREATE TABLE IF NOT EXISTS daily%s   (d Date)\n" +
		"    ENGINE = MergeTree ORDER BY d;\n\n-- +modhouse down\nDROP TABLE IF EXISTS daily%[1]s SYNC -- gone\n")
	if p := install(t, f.engine(t)); !p.Empty() {
		t.Fatalf("install after a cosmetic edit: %+v", p)
	}
	st, err := f.engine(t).Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := st.Modules[1].Applied; len(a) != 1 || a[0].Edited {
		t.Fatalf("status reports a cosmetic edit: %+v", a)
	}
	_, err = f.engine(t).Reapply(ctx, 20260103000000)
	var unchanged *engine.UnchangedMigrationError
	if !errors.As(err, &unchanged) || unchanged.Path != daily {
		t.Fatalf("want UnchangedMigrationError, got %v", err)
	}
	if n := chtest.Strings(t, f.db, "SELECT toString(count()) FROM daily"); len(n) != 1 || n[0] != "1" {
		t.Fatalf("rows of daily after the refused reapply: %v", n)
	}

	f.fs[daily] = f.sql("CREATE TABLE IF NOT EXISTS daily%s (d Date32) ENGINE = MergeTree ORDER BY d\n" +
		"-- +goose Down\nDROP TABLE IF EXISTS daily%[1]s SYNC")
	_, err = f.engine(t).Install(ctx)
	var edited *engine.EditedMigrationError
	if !errors.As(err, &edited) {
		t.Fatalf("one token changed: want EditedMigrationError, got %v", err)
	}
}

// TestPlanDestructive: plan lists the statements of a pending migration that destroy
// data, whether an exception allows them or not; install does not refuse them.
func TestPlanDestructive(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	install(t, f.engine(t))
	const drop = "reports/migrations/20260104000000_drop.sql"
	f.fs[drop] = f.sql("ALTER TABLE daily%s ADD COLUMN IF NOT EXISTS x UInt8, DROP COLUMN IF EXISTS x;\n" +
		"-- +modhouse allow destructive_change: a test\nTRUNCATE TABLE IF EXISTS daily%[1]s")
	p, err := f.engine(t).Plan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range p.Modules {
		for _, mig := range m.Migrations {
			for _, d := range mig.Destructive {
				got = append(got, fmt.Sprintf("%s:%d %s", mig.Path, d.Line, strings.Fields(d.What)[0]))
			}
		}
	}
	if want := []string{drop + ":1 DROP", drop + ":3 TRUNCATE"}; !slices.Equal(got, want) {
		t.Fatalf("destructive %v, want %v", got, want)
	}
	if p := install(t, f.engine(t)); p.Empty() {
		t.Fatal("install refused or skipped the destructive migration")
	}
}

// TestRollbackWithoutVars: an Engine without WithVars rolls back a migration whose Down
// has a placeholder with an error naming the variable (it used to panic on a nil lookup).
func TestRollbackWithoutVars(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs["reports/migrations/20260104000000_weekly.sql"] = f.sql("CREATE TABLE IF NOT EXISTS weekly%s (d Date) " +
		"ENGINE = MergeTree ORDER BY d\n-- +goose Down\nDROP TABLE IF EXISTS ${WEEKLY}%[1]s SYNC")
	install(t, f.engine(t, engine.WithVars(engine.Vars{"WEEKLY": "weekly"})))

	_, err := f.engine(t).Rollback(t.Context(), 0)
	if err == nil || !strings.Contains(err.Error(), "WEEKLY") {
		t.Fatalf("want an error naming WEEKLY, got %v", err)
	}
}

// TestRollbackRefusals: rollback and reapply refuse, before anything runs, a database
// without state, a version no selected module has, a module with nothing applied, a
// version that is not applied and a version whose file is gone (reapply).
func TestRollbackRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs["extra/module.yaml"] = file("depends_on: [core]\n")
	ctx := t.Context()
	refused := func(what string, err error, target any, text string) {
		t.Helper()
		if !errors.As(err, target) || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: want %T with %q, got %v", what, target, text, err)
		}
	}
	_, err := f.engine(t).Rollback(ctx, 0)
	if !errors.Is(err, engine.ErrNotManaged) {
		t.Fatalf("fresh database: want ErrNotManaged, got %v", err)
	}

	install(t, f.engine(t))
	events := f.events(t)
	var unknown *engine.UnknownTargetError
	_, err = f.engine(t).Rollback(ctx, 20990101000000)
	refused("unknown version", err, &unknown, "version 20990101000000 is no migration of the selected modules")
	_, err = f.engine(t).Rollback(ctx, 20260101000000, engine.Modules("reports"))
	refused("a version of a module not selected", err, &unknown, "version 20260101000000")
	var notApplied *engine.NotAppliedError
	_, err = f.engine(t).Reapply(ctx, 0)
	refused("reapply without a version", err, &notApplied, "version 0 is not applied")
	if _, err = f.engine(t).Rollback(ctx, 0, engine.Modules("extra")); !errors.Is(err, engine.ErrNothingToRollBack) {
		t.Errorf("empty module: want ErrNothingToRollBack, got %v", err)
	}
	delete(f.fs, "reports/migrations/20260103000000_daily.sql")
	var missing *engine.MissingFileError
	_, err = f.engine(t).Reapply(ctx, 20260103000000)
	refused("reapply of a deleted file", err, &missing, `module "reports" has no migration file of version 20260103000000`)
	want(t, "events after the refusals", f.events(t), events)
}

// TestConcurrentInstall: two installs on a fresh database, two adopts on an adoptable
// one; exactly one applies, the other waits for the lock, re-plans and finds nothing to
// do.
func TestConcurrentInstall(t *testing.T) {
	t.Parallel()
	t.Run("fresh", func(t *testing.T) {
		concurrentInstall(t, nil, nil, 5)
	})
	t.Run("adoptable", func(t *testing.T) {
		concurrentInstall(t, nil, func(f *fixture) {
			for p := range f.fs {
				if strings.HasPrefix(p, "core/migrations/") {
					delete(f.fs, p)
				}
			}
			for _, p := range []string{
				"core/schema/01_table/users.sql", "core/schema/03_view/users_v.sql", "core/schema/07_sink/users_sink.sql",
			} {
				f.exec(t, string(f.fs[p].Data))
			}
			f.lockFromDB(t, "core")
		}, 1, engine.Modules("core"))
	})
}

func concurrentInstall(t *testing.T, opts []engine.Option, setup func(*fixture), wantEvents int,
	run ...engine.RunOption,
) {
	t.Helper()
	f := newFixture(t)
	if setup != nil {
		setup(f)
	}
	f.engine(t, opts...) // schema.lock before the runs
	ctx := context.Background()
	var (
		wg    sync.WaitGroup
		plans [2]*engine.Plan
		errs  [2]error
	)
	for i := range 2 {
		wg.Go(func() {
			//nolint:contextcheck // the scratch databases live as long as the test
			eng := f.engineOn(t, f.db, f.fs, opts...)
			if setup != nil {
				plans[i], errs[i] = eng.Adopt(ctx, run...)
			} else {
				plans[i], errs[i] = eng.Install(ctx, run...)
			}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("install %d: %v", i, err)
		}
	}
	applied := 0
	for _, p := range plans {
		if !p.Empty() {
			applied++
		}
	}
	want(t, "runs that applied", applied, 1)

	events := f.events(t)
	seen := make(map[string]int)
	for _, e := range events {
		seen[e]++
	}
	for e, n := range seen {
		if n > 1 {
			t.Fatalf("duplicate event %s (%d times) in %v", e, n, slices.Sorted(maps.Keys(seen)))
		}
	}
	want(t, "events", len(events), wantEvents)
}

// An ALTER ON CLUSTER of a Replicated table runs on one replica and reaches the other by
// replication: modhouse waits for every replica (alter_sync = 2), so replica 2 has the
// column when the migration is done (docs/research/SERVER_FACTS.md, A2).
func TestOnClusterAlterReachesEveryReplica(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if !f.env.IsCluster() {
		t.Skip("needs cluster topology")
	}
	f.fs["reports/migrations/20260104000000_replicated.sql"] = file("CREATE TABLE IF NOT EXISTS rt ON CLUSTER '{cluster}' " +
		"(id UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/tables/{cluster}/{database}/rt', '{replica}') " +
		"ORDER BY id;\nALTER TABLE rt ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS c UInt8;\n")
	// The ALTERs are logged also where the profile does not (server config odd).
	install(t, f.engine(t, engine.WithTopology(engine.Topology{
		Cluster: "{cluster}", InsertQuorum: 2, Settings: map[string]string{"log_queries": "1"},
	})))
	db := dbName(t, f.db)
	var columns uint64
	if err := f.db.QueryRowContext(t.Context(), "SELECT count() FROM clusterAllReplicas('{cluster}', "+
		"system.columns) WHERE database = ? AND table = 'rt' AND name = 'c'", db).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	want(t, "replicas with the column", columns, uint64(f.env.Replicas()))
	f.exec(t, "SYSTEM FLUSH LOGS")
	var settings []string
	if err := f.db.QueryRowContext(t.Context(), "SELECT groupUniqArray(Settings['alter_sync']) FROM system.query_log WHERE type = 'QueryFinish' AND current_database = ? AND "+
		"query_kind = 'Alter' AND log_comment LIKE '%20260104000000_replicated%'", db).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	want(t, "alter_sync of the ALTER", settings, []string{"2"})
}

// TestOnClusterWaitsForAllHosts: a user whose profile sets distributed_ddl_output_mode
// = 'never_throw' would not see an ON CLUSTER statement fail on another host; modhouse sets
// 'throw' per query, so the failure on ch2 fails the migration.
func TestOnClusterWaitsForAllHosts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if !f.env.IsCluster() {
		t.Skip("needs cluster topology")
	}
	db := dbName(t, f.db)
	user := "u_" + db
	f.exec(t, "CREATE USER "+user+" ON CLUSTER '{cluster}' IDENTIFIED WITH plaintext_password BY 'p' "+
		"SETTINGS distributed_ddl_output_mode = 'never_throw'")
	t.Cleanup(func() {
		_, _ = f.db.ExecContext(context.Background(), "DROP USER IF EXISTS "+user+" ON CLUSTER '{cluster}'")
	})
	f.exec(t, "GRANT ON CLUSTER '{cluster}' ALL ON "+db+".* TO "+user)
	f.exec(t, "GRANT ON CLUSTER '{cluster}' CLUSTER, REMOTE, SELECT ON *.* TO "+user)
	f.exec(t, "CREATE TABLE only_ch1 (id UInt8) ENGINE = MergeTree ORDER BY id") // ch1 only

	u, err := url.Parse(f.env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	u.User, u.Path = url.UserPassword(user, "p"), "/"+db
	conn := chtest.Open(t, chtest.Env{DSN: u.String()})
	alter := "ALTER TABLE only_ch1 ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS c UInt8"
	if _, err := conn.ExecContext(t.Context(), alter); err != nil {
		t.Fatalf("control: with output mode 'never_throw' the statement should not fail: %v", err)
	}

	f.fs = fstest.MapFS{"m/migrations/20260101000000_alter.sql": file(alter)}
	eng, err := engine.New(conn, f.fs, engine.WithTopology(engine.Topology{Cluster: "{cluster}"}),
		engine.WithLock(engine.LockConfig{Off: true}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "only_ch1") {
		t.Fatalf("want the failure on ch2, got %v", err)
	}
}

// TestLockTimeout: a lock held by another run refuses after the timeout; deleted by the
// SQL of the playbook (docs/guides/MIGRATION_PLAYBOOK.md, "A lock left behind"), the
// install runs.
func TestLockTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.createLockTable(t, "other:1:x", 0)

	eng := f.engine(t, engine.WithLock(engine.LockConfig{Timeout: 2 * time.Second}))
	_, err := eng.Install(ctx)
	var timeout *engine.LockTimeoutError
	if !errors.As(err, &timeout) || timeout.Owner != "other:1:x" {
		t.Fatalf("want LockTimeoutError of other:1:x, got %v", err)
	}

	f.releaseLockByHand(t)
	install(t, eng)
}

func TestStaleLockTakeover(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	eng := f.engine(t, engine.WithLock(engine.LockConfig{TTL: 10 * time.Second, Timeout: 10 * time.Second}))
	f.createLockTable(t, "crashed:1:x", time.Minute)
	install(t, eng)
}
