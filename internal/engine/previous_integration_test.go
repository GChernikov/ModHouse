//go:build integration

package engine_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// previousFixture is the install fixture with aliases on the migrations of core, the
// schema of core as another migrator left it after V1 (users without name) and the
// table of that migrator.
func previousFixture(t *testing.T, applied ...string) *fixture {
	t.Helper()
	f := newFixture(t)
	f.fs["core/migrations/20260101000000_users.sql"] = f.sql("-- +modhouse alias V1\n" +
		"CREATE TABLE IF NOT EXISTS users%s (id UInt64) ENGINE = MergeTree ORDER BY id")
	f.fs["core/migrations/20260102000000_name.sql"] = f.sql("-- +modhouse alias V2\n" +
		"ALTER TABLE users%s ADD COLUMN IF NOT EXISTS name String\n" +
		"-- +goose Down\nALTER TABLE users%[1]s DROP COLUMN IF EXISTS name")
	f.engine(t) // schema.lock of the head
	f.exec(t, string(f.fs["core/migrations/20260101000000_users.sql"].Data))
	for _, p := range []string{"core/schema/03_view/users_v.sql", "core/schema/07_sink/users_sink.sql"} {
		f.exec(t, string(f.fs[p].Data))
	}
	f.exec(t, "CREATE TABLE schema_migrations (version String) ENGINE = MergeTree ORDER BY version")
	for _, v := range applied {
		f.exec(t, "INSERT INTO schema_migrations VALUES ('"+v+"')")
	}

	return f
}

var previous = engine.WithAdopt(engine.AdoptConfig{Auto: true, Previous: "SELECT version FROM schema_migrations"})

// TestAdoptPrevious: auto-adopt with adopt.previous records the migrations the previous
// migrator applied (their alias among its names), executes the others, compares the
// module with schema.lock after them and records it installed only then; a run after a
// difference compares it again and completes the adopt. The alias is in the journal.
func TestAdoptPrevious(t *testing.T) {
	t.Parallel()
	f := previousFixture(t, "V1")
	core := engine.Modules("core")
	f.exec(t, "ALTER TABLE users ADD COLUMN extra UInt8")

	plan, err := f.engine(t, previous).Plan(t.Context(), core)
	if err != nil {
		t.Fatal(err)
	}
	steps := make([]string, 0, len(plan.Modules[0].Migrations))
	for _, m := range plan.Modules[0].Migrations {
		steps = append(steps, strings.Join(m.Aliases, ",")+" "+string(m.Step))
	}
	want(t, "plan", steps, []string{"V1 record", "V2 execute"})

	_, err = f.engine(t, previous).Install(t.Context(), core)
	var lockErr *engine.SchemaLockError
	if !errors.As(err, &lockErr) || !slices.Equal(lockErr.Mismatched, []string{"core/users"}) {
		t.Fatalf("want SchemaLockError for users, got %v", err)
	}
	want(t, "events", f.events(t), []string{"core/20260101000000 adopt", "core/20260102000000 executed"})

	f.exec(t, "ALTER TABLE users DROP COLUMN extra")
	install(t, f.engine(t, previous), core)
	want(t, "events", f.events(t), []string{
		"core/20260101000000 adopt", "core/20260102000000 executed", "core/0 adopt",
	})
	rows, err := f.db.QueryContext(t.Context(), "SELECT version, ifNull(alias, '-') FROM modhouse_versions "+
		"ORDER BY event_at SETTINGS select_sequential_consistency = 1")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var aliases []string
	for rows.Next() {
		var (
			v int64
			a string
		)
		if err := rows.Scan(&v, &a); err != nil {
			t.Fatal(err)
		}
		aliases = append(aliases, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want(t, "aliases", aliases, []string{"V1", "V2", "-"})

	// The migration the previous migrator applied rolls back by its Down section.
	if _, err := f.engine(t).Rollback(t.Context(), 20260102000000); err != nil {
		t.Fatal(err)
	}
	want(t, "name after rollback", f.usersHas(t, "name"), false)
}

// TestAdoptPreviousRefused: a name of the previous migrator no migration has as its
// alias, and a migration it applied after one it did not, refuse the adopt before any
// change; a database the previous migrator took to the head is compared before.
func TestAdoptPreviousRefused(t *testing.T) {
	t.Parallel()
	core := engine.Modules("core")
	for _, c := range []struct {
		name    string
		applied []string
		check   func(*engine.PreviousError) bool
	}{
		{"unknown", []string{"V1", "V9"}, func(e *engine.PreviousError) bool { return slices.Equal(e.Unknown, []string{"V9"}) }},
		{"gap", []string{"V2"}, func(e *engine.PreviousError) bool {
			return e.Gap == "core/migrations/20260102000000_name.sql" && e.Before == "core/migrations/20260101000000_users.sql"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := previousFixture(t, c.applied...)
			_, err := f.engine(t, previous).Install(t.Context(), core)
			var pe *engine.PreviousError
			if !errors.As(err, &pe) || !c.check(pe) || !errcode.IsFinding(errcode.Code(err)) {
				t.Fatalf("got %v", err)
			}
			if slices.Contains(f.tables(t), "modhouse_versions") {
				t.Fatal("state tables created")
			}
		})
	}

	// A migration that squashes V0 and V1 of the previous migrator, which applied V1 only.
	t.Run("partly", func(t *testing.T) {
		t.Parallel()
		f := previousFixture(t, "V1")
		f.fs["core/migrations/20260101000000_users.sql"] = f.sql("-- +modhouse alias V0\n-- +modhouse alias V1\n" +
			"CREATE TABLE IF NOT EXISTS users%s (id UInt64) ENGINE = MergeTree ORDER BY id")
		_, err := f.engine(t, previous).Install(t.Context(), core)
		var pe *engine.PreviousError
		if !errors.As(err, &pe) || pe.Partly != "core/migrations/20260101000000_users.sql" {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("head", func(t *testing.T) {
		t.Parallel()
		f := previousFixture(t, "V1", "V2")
		f.exec(t, "ALTER TABLE users ADD COLUMN IF NOT EXISTS name String")
		f.exec(t, "ALTER TABLE users ADD COLUMN extra UInt8")
		_, err := f.engine(t, previous).Install(t.Context(), core)
		var lockErr *engine.SchemaLockError
		if !errors.As(err, &lockErr) || slices.Contains(f.tables(t), "modhouse_versions") {
			t.Fatalf("want SchemaLockError before any change, got %v", err)
		}
		f.exec(t, "ALTER TABLE users DROP COLUMN extra")
		install(t, f.engine(t, previous), core)
		want(t, "events", f.events(t), []string{
			"core/20260101000000 adopt", "core/20260102000000 adopt", "core/0 adopt",
		})
	})
}
