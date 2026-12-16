//go:build integration

package engine_test

import (
	"bytes"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/runner"
)

// objectsOf returns every object of the database of db, hidden and state tables too.
func objectsOf(t *testing.T, db *sql.DB) []string {
	t.Helper()

	return chtest.Strings(t, db, "SELECT name FROM system.tables WHERE database = currentDatabase() ORDER BY name")
}

// runRendered executes a rendered file as a client does: each statement in order, in one
// session that starts in another database.
func runRendered(t *testing.T, env chtest.Env, script string) error {
	t.Helper()
	conn, err := chtest.Open(t, env).Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, text := range runner.Texts(script) {
		if _, err := conn.ExecContext(t.Context(), text); err != nil {
			return err
		}
	}

	return nil
}

// zooModule is zooFS with the schema.lock of schema refresh and no migrations.
func zooModule(t *testing.T, env chtest.Env) fstest.MapFS {
	t.Helper()
	fsys := zooFS(env)
	delete(fsys, "z/migrations/20260101000000_init.sql")

	return shopLocks(t, env, fsys)
}

// TestSchemaOnly (docs/spec/CLI.md, "schema render", "schema install"): the rendered file
// run by a client, schema install one by one and in parallel, and a managed install give
// the same objects; only the last has state tables. Two renders are equal, and nothing
// but the target is written.
func TestSchemaOnly(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	fsys := zooModule(t, env)
	before := maps.Clone(fsys)
	managed := chtest.Database(t, env)
	install(t, testEngine(t, env, managed, fsys))

	t.Run("render", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := chtest.Database(t, env)
		var log bytes.Buffer
		eng := testEngine(t, env, db, fsys, engine.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
		a, err := eng.Render(ctx, engine.Modules("z"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := testEngine(t, env, db, fsys).Render(ctx, engine.Modules("z"))
		if err != nil {
			t.Fatal(err)
		}
		if a.SQL != b.SQL {
			t.Errorf("two renders differ:\n%s\n---\n%s", a.SQL, b.SQL)
		}
		if a.Objects != len(zooFS(env))-1 || a.Statements != a.Objects || a.Database != dbName(t, db) {
			t.Errorf("result %+v", a)
		}
		if got := objectsOf(t, db); len(got) > 0 {
			t.Errorf("render created %v", got)
		}
		if strings.Contains(log.String(), "PASSWORD") {
			t.Errorf("the log has the SQL:\n%s", log.String())
		}
		if err := runRendered(t, env, a.SQL); err != nil {
			t.Fatal(err)
		}
		diffOK(t, managed, db)
		want(t, "state tables", slices.Contains(objectsOf(t, db), "modhouse_versions"), false)
		if err := testEngine(t, env, db, fsys).CheckSchemaLock(ctx); err != nil {
			t.Errorf("the rendered schema against schema.lock: %v", err)
		}
	})
	for _, parallel := range []int{1, 4} {
		t.Run("install", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := chtest.Database(t, env)
			eng := testEngine(t, env, db, fsys, engine.WithParallel(parallel))
			res, err := eng.InstallSchema(ctx, engine.Modules("z"))
			if err != nil {
				t.Fatal(err)
			}
			want(t, "result", *res, engine.SchemaInstall{
				Database: dbName(t, db), Outcome: engine.SchemaInstalled, Modules: []string{"z"}, Objects: len(zooFS(env)) - 1,
			})
			diffOK(t, managed, db)
			for _, n := range objectsOf(t, db) {
				if strings.HasPrefix(n, "modhouse_") {
					t.Errorf("schema install created %s", n)
				}
			}
			// Again: refused, and nothing changes.
			res, err = eng.InstallSchema(ctx, engine.Modules("z"))
			var full *engine.TargetNotEmptyError
			if !errors.As(err, &full) || res != nil || !errcode.IsFinding(errcode.Code(err)) {
				t.Errorf("a repeated install: %+v %v", res, err)
			}
			diffOK(t, managed, db)
		})
	}
	t.Cleanup(func() {
		if !maps.EqualFunc(before, fsys, func(a, b *fstest.MapFile) bool { return bytes.Equal(a.Data, b.Data) }) {
			t.Error("the files of the project changed")
		}
	})
}

// TestSchemaOnlyOrder: modules in the order of their dependencies, the only view of a
// stream after everything of every module.
func TestSchemaOnlyOrder(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	db := chtest.Database(t, env)
	fsys := withLocks(t, env, flowFS(env), func(d *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return flowEngine(t, env, d, fsys, backlogDir(t, d))
	})
	eng := flowEngine(t, env, db, fsys, backlogDir(t, db))
	res, err := eng.Render(ctx, engine.Modules("agg"))
	if err != nil {
		t.Fatal(err)
	}
	want(t, "modules", res.Modules, []string{"src", "agg"})
	last := -1
	for _, f := range []string{"src/schema/raw.sql", "agg/schema/daily.sql", "agg/schema/mv_daily.sql", "src/schema/mv_events.sql"} {
		at := strings.Index(res.SQL, "\n-- "+f+"\n")
		if at <= last {
			t.Errorf("%s is out of order:\n%s", f, res.SQL)
		}
		last = at
	}
	if _, err := eng.InstallSchema(ctx, engine.Modules("agg")); err != nil {
		t.Fatal(err)
	}
}

// TestSchemaOnlyRefused: a module whose schema is in its migrations, and a value missing,
// are refused by render and install before anything is written; the migrations of a
// module with schema files are not read.
func TestSchemaOnlyRefused(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	migrationsOnly := fstest.MapFS{
		"m/module.yaml": file(""),
		"m/migrations/20260101000000_t.sql": file(env.SQL(
			"CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id")),
	}
	eng := testEngine(t, env, db, migrationsOnly)
	var ns *engine.NoSchemaError
	if _, err := eng.Render(t.Context()); !errors.As(err, &ns) || !slices.Equal(ns.Modules, []string{"m"}) {
		t.Errorf("render of a module of migrations: %v", err)
	}
	if res, err := eng.InstallSchema(t.Context()); !errors.As(err, &ns) || res != nil {
		t.Errorf("install of a module of migrations: %+v %v", res, err)
	}
	withVar := shopLocks(t, env, graphFS(env, map[string]string{
		"t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64, at DateTime) ENGINE = MergeTree ORDER BY id " +
			"TTL at + toIntervalDay(9)",
	}))
	withVar["g/schema/t.sql"] = file(strings.Replace(string(withVar["g/schema/t.sql"].Data), "toIntervalDay(9)",
		"toIntervalDay(${DAYS})", 1))
	if _, err := testEngine(t, env, db, withVar).Render(t.Context()); err == nil ||
		!strings.Contains(explain(err), "DAYS") {
		t.Errorf("render without a value: %v", err)
	}
	if got := objectsOf(t, db); len(got) > 0 {
		t.Errorf("created %v", got)
	}
}

// TestSchemaInstallNotEmpty: any object makes the database not empty, also a detached one,
// the state tables and one on another replica only.
func TestSchemaInstallNotEmpty(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	fsys := shopLocks(t, env, graphFS(env, map[string]string{
		"t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id",
	}))
	for name, c := range map[string]struct {
		sql  []string
		want string
	}{
		"the same table": {[]string{string(fsys["g/schema/t.sql"].Data)}, "t"},
		"another object": {[]string{env.SQL("CREATE VIEW legacy@on AS SELECT 1 AS x")}, "legacy"},
		"a detached table": {[]string{
			env.SQL("CREATE TABLE gone@on (id UInt64) ENGINE = MergeTree ORDER BY id"),
			env.SQL("DETACH TABLE gone@on PERMANENTLY"),
		}, "gone (detached)"},
		"a journal": {
			[]string{env.SQL("CREATE TABLE modhouse_versions@on (v UInt64) ENGINE = MergeTree ORDER BY v")},
			"modhouse_versions",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			for _, s := range c.sql {
				execOK(t, db, s)
			}
			before := objectsOf(t, db)
			res, err := testEngine(t, env, db, fsys).InstallSchema(t.Context(), engine.Modules("g"))
			var full *engine.TargetNotEmptyError
			if !errors.As(err, &full) || res != nil || !slices.Equal(full.Objects, []string{c.want}) {
				t.Fatalf("want TargetNotEmptyError with %s, got %+v %v", c.want, res, err)
			}
			want(t, "objects", objectsOf(t, db), before)
		})
	}
	t.Run("another replica", func(t *testing.T) {
		t.Parallel()
		if !env.IsCluster() || env.IsReplicated() {
			t.Skip("needs two replicas of a database that does not replicate")
		}
		db := chtest.Database(t, env)
		other, err := sql.Open("clickhouse", env.ReplicaDSN(t, 1, dbName(t, db)))
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		execOK(t, other, "CREATE TABLE stray (id UInt64) ENGINE = MergeTree ORDER BY id")
		_, err = testEngine(t, env, db, fsys).InstallSchema(t.Context(), engine.Modules("g"))
		var full *engine.TargetNotEmptyError
		if !errors.As(err, &full) || !slices.Equal(full.Objects, []string{"stray"}) {
			t.Errorf("an object of another replica: %v", err)
		}
		execOK(t, other, "DROP DATABASE "+dbName(t, db)+" SYNC")
		if _, err = testEngine(t, env, db, fsys).InstallSchema(t.Context(), engine.Modules("g")); err == nil ||
			!strings.Contains(err.Error(), "replica(s)") {
			t.Errorf("a replica without the database: %v", err)
		}
	})
}

// TestSchemaInstallIncomplete: once a statement may have run a failure is never an
// installed schema: a statement the server refuses, and a schema that is not the one of
// schema.lock. Nothing is dropped, and the next run refuses the database.
func TestSchemaInstallIncomplete(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	base := shopLocks(t, env, graphFS(env, map[string]string{
		"a.sql": "CREATE TABLE IF NOT EXISTS a@on (id UInt64, n UInt32) ENGINE = MergeTree ORDER BY id",
		"b.sql": "CREATE OR REPLACE VIEW b@on AS SELECT id, n FROM a",
	}))
	for name, c := range map[string]struct {
		file, sql string
		left      []string
		check     func(error) bool
	}{
		"a refused statement": {
			"b", "CREATE OR REPLACE VIEW b@on AS SELECT id, no_such_column FROM a",
			[]string{"a"},
			func(err error) bool { return strings.Contains(err.Error(), "no_such_column") },
		},
		"another type than the lock": {
			"a", "CREATE TABLE IF NOT EXISTS a@on (id UInt64, n UInt64) ENGINE = MergeTree ORDER BY id",
			[]string{"a", "b"},
			func(err error) bool {
				var le *engine.SchemaLockError

				return errors.As(err, &le) && slices.Contains(le.Mismatched, "g/a")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			fsys := maps.Clone(base)
			fsys["g/schema/"+c.file+".sql"] = file(env.SQL(c.sql))
			eng := testEngine(t, env, db, fsys)
			res, err := eng.InstallSchema(t.Context(), engine.Modules("g"))
			if err == nil || res == nil || res.Outcome != engine.SchemaIncomplete || !c.check(err) {
				t.Fatalf("got %+v %v", res, err)
			}
			want(t, "objects left", objectsOf(t, db), c.left)
			var full *engine.TargetNotEmptyError
			if _, err := eng.InstallSchema(t.Context(), engine.Modules("g")); !errors.As(err, &full) {
				t.Errorf("the next run: %v", err)
			}
		})
	}
}
