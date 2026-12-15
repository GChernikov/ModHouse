//go:build integration

package engine_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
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
	for _, text := range sqlfile.UpTexts(script) {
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
		a, err := eng.Render(ctx, map[string]string{"max_threads": "3"}, engine.Modules("z"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := testEngine(t, env, db, fsys).Render(ctx, map[string]string{"max_threads": "3"}, engine.Modules("z"))
		if err != nil {
			t.Fatal(err)
		}
		if a.SQL != b.SQL {
			t.Errorf("two renders differ:\n%s\n---\n%s", a.SQL, b.SQL)
		}
		if a.Objects != len(zooFS(env))-1 || a.Statements != a.Objects || a.Database != dbName(t, db) ||
			!slices.Contains(a.Settings, "max_threads") {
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
	res, err := eng.Render(ctx, nil, engine.Modules("agg"))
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

// TestSchemaOnlyRefused: files and values that do not give the whole schema are refused by
// render and install, with the reason, before anything is written.
func TestSchemaOnlyRefused(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	base := graphFS(env, map[string]string{
		"t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64, n String, at DateTime) ENGINE = MergeTree ORDER BY id " +
			"TTL at + toIntervalDay(${DAYS})",
		"d.sql": "CREATE DICTIONARY IF NOT EXISTS d@on (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER " +
			"'${NOTE}' PASSWORD 'modhouse' DB '${CH_DB}' TABLE 't')) LIFETIME(0) LAYOUT(FLAT())",
		"v.sql": "CREATE OR REPLACE VIEW v@on AS SELECT dictGet('${CH_DB}.d', 'n', id) AS n FROM t",
	})
	base["other/schema/o.sql"] = file(env.SQL("CREATE TABLE IF NOT EXISTS o@on (id UInt64) ENGINE = MergeTree ORDER BY id"))
	vars := func(db, days string) engine.Option {
		return engine.WithVars(engine.Vars{"CH_DB": db, "NOTE": "default", "DAYS": days})
	}
	base = withLocks(t, env, base, func(d *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return testEngine(t, env, d, fsys, vars(dbName(t, d), "9"))
	})
	const inject = "9); SELECT 1; SELECT (1"
	edit := func(path, from, to string) func(fstest.MapFS) {
		return func(fsys fstest.MapFS) {
			s := string(fsys[path].Data)
			if !strings.Contains(s, from) {
				t.Errorf("%s has no %q:\n%s", path, from, s)
			}
			fsys[path] = file(strings.Replace(s, from, to, 1))
		}
	}
	for name, c := range map[string]struct {
		edit func(fstest.MapFS)
		opts []engine.Option
		want string
	}{
		"a migration the lock does not include": {
			func(fsys fstest.MapFS) {
				fsys["g/migrations/20260101000000_x.sql"] = file(env.SQL("ALTER TABLE t@on ADD COLUMN IF NOT EXISTS x UInt8"))
			}, nil, "20260101000000_x.sql",
		},
		"no lock":       {func(fsys fstest.MapFS) { delete(fsys, "g/schema.lock") }, nil, "schema.lock"},
		"no value":      {nil, []engine.Option{engine.WithVars(engine.Vars{"CH_DB": "x", "DAYS": "9"})}, "NOTE"},
		"a lost object": {func(fsys fstest.MapFS) { delete(fsys, "g/schema/t.sql") }, nil, "t"},
		"a value that adds a statement": {
			nil, []engine.Option{vars("", inject)}, "g/schema/t.sql",
		},
		"a hidden value":      {edit("g/schema/d.sql", "${NOTE}", "[HIDDEN]"), nil, "HIDDEN"},
		"another statement":   {edit("g/schema/t.sql", "CREATE TABLE", "SELECT 1; CREATE TABLE"), nil, "g/schema/t.sql"},
		"the source database": {nil, []engine.Option{vars("source_db", "9")}, "CH_DB"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			fsys := maps.Clone(base)
			if c.edit != nil {
				c.edit(fsys)
			}
			opts := append([]engine.Option{vars(dbName(t, db), "9")}, c.opts...)
			if name == "a value that adds a statement" {
				opts = []engine.Option{vars(dbName(t, db), inject)}
			}
			eng := testEngine(t, env, db, fsys, opts...)
			says := func(err error) bool {
				if invalid := (*engine.ValidationError)(nil); errors.As(err, &invalid) {
					return strings.Contains(fmt.Sprint(invalid.Violations), c.want)
				}

				return err != nil && errcode.Code(err) == "artifact_refused" && strings.Contains(err.Error(), c.want)
			}
			res, err := eng.Render(t.Context(), nil, engine.Modules("g"))
			if res != nil || !says(err) {
				t.Errorf("render: %+v %v, want an error with %q", res, err, c.want)
			}
			ins, err := eng.InstallSchema(t.Context(), engine.Modules("g"))
			if ins != nil || !says(err) {
				t.Errorf("install: %+v %v, want an error with %q", ins, err, c.want)
			}
			if got := objectsOf(t, db); len(got) > 0 {
				t.Errorf("created %v", got)
			}
		})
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
		if !env.IsCluster() {
			t.Skip("needs two replicas")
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
			!strings.Contains(err.Error(), "does not exist on 1 replica") {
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

// TestProveSchemaReplicas: the last check of an install looks at every replica: an object
// on another one only, one it lacks and one it has otherwise are no installed schema.
func TestProveSchemaReplicas(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("needs a replica with objects of its own")
	}
	fsys := shopLocks(t, env, graphFS(env, map[string]string{
		"a.sql": "CREATE TABLE IF NOT EXISTS a@on (id UInt64, n UInt32) ENGINE = MergeTree ORDER BY id",
		"b.sql": "CREATE OR REPLACE VIEW b@on AS SELECT id, n FROM a",
	}))
	for name, c := range map[string]struct{ sql, want string }{
		"nothing":          {"SELECT 1", ""},
		"another object":   {"CREATE TABLE stray (id UInt64) ENGINE = Memory", "stray (created by something else"},
		"a missing object": {"DROP VIEW b SYNC", "b"},
		"another query":    {"CREATE OR REPLACE VIEW b AS SELECT id, n + 1 AS n FROM a", "b (differs between replicas)"},
		"another column":   {"ALTER TABLE a ADD COLUMN x UInt8", "a (differs between replicas)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			eng := testEngine(t, env, db, fsys)
			if _, err := eng.InstallSchema(t.Context()); err != nil {
				t.Fatal(err)
			}
			other, err := sql.Open("clickhouse", env.ReplicaDSN(t, 1, dbName(t, db)))
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			execOK(t, other, c.sql)
			if err := eng.ProveSchema(t.Context()); c.want == "" && err != nil ||
				c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// TestSchemaInstallReplicas: a replica that does not answer is never passed over, also
// when the connection says so, and replicas are not told by their host names.
func TestSchemaInstallReplicas(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() || chtest.Scalar[uint64](t, chtest.Open(t, env),
		"SELECT count() FROM system.clusters WHERE cluster IN ('modhouse_down', 'modhouse_same_host')") == 0 {
		t.Skip("needs the clusters modhouse_down and modhouse_same_host (docker/cluster)")
	}
	fsys := shopLocks(t, env, graphFS(env, map[string]string{"v.sql": "CREATE OR REPLACE VIEW v@on AS SELECT 1 AS one"}))
	db := chtest.Database(t, env)
	for _, skip := range []string{"0", "1"} {
		conn, err := sql.Open("clickhouse", env.ReplicaDSN(t, 0, dbName(t, db))+"?skip_unavailable_shards="+skip)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		res, err := testEngine(t, env, conn, fsys, engine.WithTopology(engine.Cluster("modhouse_down", ""))).
			InstallSchema(t.Context())
		if err == nil || res != nil || !strings.Contains(err.Error(), "9001") {
			t.Errorf("skip_unavailable_shards = %s: a replica that does not answer: %+v %v", skip, res, err)
		}
	}
	want(t, "objects", objectsOf(t, db), []string(nil))

	if _, err := testEngine(t, env, db, fsys, engine.WithTopology(engine.Cluster("modhouse_same_host", ""))).
		InstallSchema(t.Context()); err != nil {
		t.Errorf("two replicas of one host name: %v", err)
	}
}

// TestSchemaInstallGrants: the grants of the statements and of reading what the database
// has are checked first; those of the state tables are not needed.
func TestSchemaInstallGrants(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs = shopLocks(t, f.env, graphFS(f.env, map[string]string{
		"t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"d.sql": "CREATE DICTIONARY IF NOT EXISTS d@on (id UInt64) PRIMARY KEY id SOURCE(NULL()) LIFETIME(0) LAYOUT(FLAT())",
	}))
	conn := f.newUser(t, "", "CREATE TABLE, SHOW TABLES ON @db.*", "SELECT, CLUSTER, REMOTE ON *.*")
	eng := testEngine(t, f.env, conn, f.fs)
	res, err := eng.InstallSchema(t.Context(), engine.Modules("g"))
	var pe *engine.PreflightError
	if !errors.As(err, &pe) || res != nil || len(pe.Problems) != 1 || !strings.Contains(err.Error(), "CREATE DICTIONARY ON") {
		t.Fatalf("want a preflight error with the dictionary grant only, got %+v %v", res, err)
	}
	want(t, "objects", objectsOf(t, f.db), []string(nil))
	f.exec(t, "GRANT"+f.env.OnCluster()+" CREATE DICTIONARY, SHOW DICTIONARIES, dictGet ON "+dbName(t, f.db)+".* TO u_"+dbName(t, f.db))
	if res, err = eng.InstallSchema(t.Context(), engine.Modules("g")); err != nil || res.Outcome != engine.SchemaInstalled {
		t.Fatalf("with the grants of the statements: %+v %v", res, err)
	}
}

// TestSchemaOnlyNested: a lock with a Nested column needs flatten_nested = 0 in the
// session; the rendered file sets it.
func TestSchemaOnlyNested(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	flatten := func(value string) engine.Option {
		o := topologyOf(env)
		o.Settings = map[string]string{"flatten_nested": value}

		return engine.WithTopology(o)
	}
	keep := flatten("0")
	fsys := graphFS(env, map[string]string{
		"t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64, n Nested(a UInt8, b String)) ENGINE = MergeTree ORDER BY id",
	})
	fsys = withLocks(t, env, fsys, func(d *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return testEngine(t, env, d, fsys, keep)
	})
	db := chtest.Database(t, env)
	_, err := testEngine(t, env, db, fsys, flatten("1")).InstallSchema(ctx, engine.Modules("g"))
	var refused *engine.ArtifactError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "flatten_nested") {
		t.Fatalf("want a refusal, got %v", err)
	}
	res, err := testEngine(t, env, db, fsys, keep).Render(ctx, nil, engine.Modules("g"))
	if err != nil {
		t.Fatal(err)
	}
	if err := runRendered(t, env, res.SQL); err != nil {
		t.Fatal(err)
	}
	if err := testEngine(t, env, db, fsys, keep).CheckSchemaLock(context.Background()); err != nil {
		t.Errorf("the rendered Nested: %v", err)
	}
}

func topologyOf(env chtest.Env) engine.Topology {
	switch {
	case env.IsCluster():
		return engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}
	case env.IsReplicated():
		return engine.Topology{Cluster: "{cluster}", Replicated: true}
	default:
		return engine.Topology{}
	}
}
