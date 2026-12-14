//go:build integration

package engine_test

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// wantDumpRefused checks that err is a refusal of a dump of type E that names want.
func wantDumpRefused[E error](t *testing.T, err error, want ...string) {
	t.Helper()
	var e E
	if !errors.As(err, &e) || errcode.Code(err) != "dump_refused" || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("want %T, got %v", e, err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the error does not name %q: %v", w, err)
		}
	}
}

// history is a module with three migrations of one table.
func history(env chtest.Env) fstest.MapFS {
	return fstest.MapFS{
		"m/module.yaml": file(""),
		"m/migrations/20260101000001_t.sql": file(env.SQL("-- +modhouse alias V1\n" +
			"CREATE TABLE IF NOT EXISTS t @on (id UInt64) ENGINE = MergeTree ORDER BY id")),
		"m/migrations/20260101000002_b.sql": file(env.SQL("-- +modhouse alias V2\n" +
			"ALTER TABLE t @on ADD COLUMN IF NOT EXISTS b UInt8")),
		"m/migrations/20260101000003_u.sql": file(env.SQL("-- +modhouse alias V3\n" +
			"CREATE TABLE IF NOT EXISTS u @on (id UInt64) ENGINE = MergeTree ORDER BY id")),
	}
}

// TestDumpBoundary (docs/spec/CLI.md, "schema dump", the migration boundary): the lock
// claims the migrations the database proves applied, never those of the files, so a fresh
// install of the dump runs the others.
func TestDumpBoundary(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	const v1 = 20260101000001
	fsys := history(env)

	t.Run("journal", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := chtest.Database(t, env)
		eng := testEngine(t, env, db, fsys)
		first := fstest.MapFS{}
		for _, p := range []string{"m/module.yaml", "m/migrations/20260101000001_t.sql"} {
			first[p] = fsys[p]
		}
		install(t, testEngine(t, env, db, first))
		d, err := eng.Dump(ctx, "m")
		if err != nil {
			t.Fatal(err)
		}
		want(t, "migration", d.Lock.Migration, int64(v1))

		fresh, full := chtest.Database(t, env), chtest.Database(t, env)
		install(t, testEngine(t, env, fresh, withDump(fsys, d)))
		install(t, testEngine(t, env, full, fsys))
		if rep, err := engine.Diff(ctx, full, fresh); err != nil || !rep.OK() {
			t.Errorf("an install of the dump differs from one of the migrations: %+v %v", rep, err)
		}
		// Everything applied: the newest migration.
		install(t, eng)
		if d, err = eng.Dump(ctx, "m"); err != nil {
			t.Fatal(err)
		}
		want(t, "migration", d.Lock.Migration, int64(20260101000003))
	})

	t.Run("nothing proves it", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := chtest.Database(t, env)
		execOK(t, db, env.SQL("CREATE TABLE t @on (id UInt64) ENGINE = MergeTree ORDER BY id"))
		eng := testEngine(t, env, db, fsys)
		_, err := eng.Dump(ctx, "m")
		wantDumpRefused[*engine.BoundaryError](t, err, "module m", "adopt.previous")
		_, err = eng.Dump(ctx, "m", engine.Objects("t"))
		wantDumpRefused[*engine.BoundaryError](t, err, "--objects")
		// Without migrations the lock has no boundary; a partial dump keeps that of the lock.
		d, err := testEngine(t, env, db, fstest.MapFS{"m/module.yaml": file("")}).Dump(ctx, "m")
		if err != nil {
			t.Fatal(err)
		}
		want(t, "migration", d.Lock.Migration, int64(0))
		d.Lock.Migration = v1
		_, err = testEngine(t, env, db, withDump(fsys, d)).Dump(ctx, "m", engine.Objects("t"))
		wantDumpRefused[*engine.BoundaryError](t, err, "does not have the module")
	})

	t.Run("previous migrator", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		db := chtest.Database(t, env)
		execOK(t, db, env.SQL("CREATE TABLE t @on (id UInt64) ENGINE = MergeTree ORDER BY id"))
		execOK(t, db, env.SQL("CREATE TABLE log @on (v String) ENGINE = @replicated(log) ORDER BY v"))
		execOK(t, db, "INSERT INTO log VALUES ('V1')")
		eng := testEngine(t, env, db, fsys, previousLog)
		d, err := eng.Dump(ctx, "m")
		if err != nil {
			t.Fatal(err)
		}
		want(t, "migration", d.Lock.Migration, int64(v1))
		want(t, "objects", slices.Sorted(maps.Keys(d.Lock.Objects)), []string{"log", "t"})
		// V3 without V2: no boundary says that.
		execOK(t, db, "INSERT INTO log VALUES ('V3')")
		_, err = eng.Dump(ctx, "m")
		wantDumpRefused[*engine.BoundaryError](t, err, "20260101000003_u.sql", "20260101000002_b.sql")
		execOK(t, db, "INSERT INTO log VALUES ('V9')")
		var unknown *engine.PreviousError
		if _, err = eng.Dump(ctx, "m"); !errors.As(err, &unknown) || !slices.Equal(unknown.Unknown, []string{"V9"}) {
			t.Errorf("a name without a migration: %v", err)
		}
	})

	t.Run("part of a squash", func(t *testing.T) {
		t.Parallel()
		db := chtest.Database(t, env)
		squash := fstest.MapFS{"m/module.yaml": file(""), "m/migrations/20260101000001_t.sql": file(env.SQL(
			"-- +modhouse alias V1\n-- +modhouse alias V2\n" +
				"CREATE TABLE IF NOT EXISTS t @on (id UInt64) ENGINE = MergeTree ORDER BY id"))}
		execOK(t, db, env.SQL("CREATE TABLE log @on (v String) ENGINE = @replicated(log) ORDER BY v"))
		execOK(t, db, "INSERT INTO log VALUES ('V1')")
		_, err := testEngine(t, env, db, squash, previousLog).Dump(t.Context(), "m")
		wantDumpRefused[*engine.BoundaryError](t, err, "only a part of", "20260101000001_t.sql")
	})
}

// TestDumpBoundaryManaged: the journal of an installed module is the only authority, and
// only with the files it applied: an edited, failed or unknown migration has no boundary.
func TestDumpBoundaryManaged(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	const v2, v3 = 20260101000002, 20260101000003
	db := chtest.Database(t, env)
	fsys := history(env)
	fsys["m/migrations/20260101000003_u.sql"] = file(string(fsys["m/migrations/20260101000003_u.sql"].Data) +
		env.SQL("\n-- +modhouse Down\nDROP TABLE IF EXISTS u @on"))
	install(t, testEngine(t, env, db, fsys))
	full, err := testEngine(t, env, db, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "migration", full.Lock.Migration, int64(v3))

	edited := func(path, sql string) fstest.MapFS {
		out := maps.Clone(fsys)
		out[path] = file(sql)

		return out
	}
	const b = "m/migrations/20260101000002_b.sql"
	_, err = testEngine(t, env, db, edited(b, env.SQL("-- +modhouse alias V2\n"+
		"ALTER TABLE t @on ADD COLUMN IF NOT EXISTS b UInt16"))).Dump(ctx, "m")
	wantDumpRefused[*engine.BoundaryError](t, err, b, "edited")
	if _, err = testEngine(t, env, db, edited(b, env.SQL("-- +modhouse alias V2\n-- a comment\n"+
		"ALTER TABLE t @on\n  ADD COLUMN IF NOT EXISTS b UInt8"))).Dump(ctx, "m"); err != nil {
		t.Errorf("a cosmetic edit: %v", err)
	}
	older := maps.Clone(fsys)
	delete(older, "m/migrations/20260101000003_u.sql")
	_, err = testEngine(t, env, db, older).Dump(ctx, "m")
	wantDumpRefused[*engine.BoundaryError](t, err, "20260101000003_u.sql", "newer than every file")

	_, err = testEngine(t, env, db, fsys, engine.WithDump(engine.DumpConfig{Exclude: []string{"u"}})).Dump(ctx, "m")
	wantDumpRefused[*engine.BoundaryError](t, err, "dump.exclude", "u")

	// A partial dump merges into the lock of the same migrations only.
	partial := func(boundary int64) error {
		lock := *full.Lock
		lock.Migration = boundary
		d := *full
		d.Lock = &lock
		got, err := testEngine(t, env, db, withDump(fsys, &d)).Dump(t.Context(), "m", engine.Objects("t"))
		if err == nil {
			want(t, "partial", []any{got.Partial, got.Lock.Migration, len(got.Files)}, []any{true, boundary, 1})
		}

		return err
	}
	if err := partial(v3); err != nil {
		t.Errorf("a partial dump of the same migrations: %v", err)
	}
	wantDumpRefused[*engine.BoundaryError](t, partial(v2), "--objects", "at 20260101000002")

	// A rollback counts, whatever the previous migrator remembers; its journal is not read.
	if _, err := testEngine(t, env, db, fsys, engine.WithAllowRollback(true)).Rollback(ctx, 0); err != nil {
		t.Fatal(err)
	}
	gone := engine.WithAdopt(engine.AdoptConfig{Previous: "SELECT v FROM no_such_table"})
	d, err := testEngine(t, env, db, fsys, gone).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "migration after the rollback", d.Lock.Migration, int64(v2))
	wantDumpRefused[*engine.BoundaryError](t, partial(v3), "at migration 20260101000002")

	// A failed migration may have changed a part of the schema.
	broken := edited("m/migrations/20260101000003_u.sql", "SELECT throwIf(1)")
	if _, err := testEngine(t, env, db, broken).Install(ctx); err == nil {
		t.Fatal("the migration did not fail")
	}
	_, err = testEngine(t, env, db, broken).Dump(ctx, "m")
	wantDumpRefused[*engine.BoundaryError](t, err, "20260101000003_u.sql", "failed")
}

var previousLog = engine.WithAdopt(engine.AdoptConfig{Previous: "SELECT v FROM log"})

// TestRefreshNewModule: a base ref without the module is no base for its migrations when
// schema/ has no lock that says which of them it includes: refresh refuses, instead of
// recording migrations whose effect schema/ lacks.
func TestRefreshNewModule(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	fsys := history(env)
	fsys["m/schema/t.sql"] = file(env.SQL("CREATE TABLE IF NOT EXISTS t @on (id UInt64) ENGINE = MergeTree ORDER BY id"))
	for name, base := range map[string]fstest.MapFS{
		"no modules": {}, "another module": {"other/module.yaml": file("")},
	} {
		_, err := testEngine(t, env, chtest.Database(t, env), fsys).RefreshSchemas(ctx, engine.BaseFS(base))
		var refused *engine.BaseRefError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "module m") {
			t.Errorf("%s: want BaseRefError, got %v", name, err)
		}
	}
	// Without schema/ the migrations run: the first refresh of a module.
	delete(fsys, "m/schema/t.sql")
	dumps, err := testEngine(t, env, chtest.Database(t, env), fsys).
		RefreshSchemas(ctx, engine.BaseFS(fstest.MapFS{}), engine.Modules("m"))
	if err != nil {
		t.Fatal(err)
	}
	want(t, "objects", slices.Sorted(maps.Keys(dumps[0].Lock.Objects)), []string{"t", "u"})
	if !strings.Contains(dumps[0].Lock.Objects["t"].DDL, "`b`") {
		t.Errorf("the refreshed t misses a migration: %s", dumps[0].Lock.Objects["t"].DDL)
	}
}

// TestDumpExclude (docs/spec/CONFIG.md, dump.exclude): an excluded object is in no file
// and no lock entry of a full dump, and what references it cannot be dumped without it.
func TestDumpExclude(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	db := chtest.Database(t, env)
	for _, s := range []string{
		"CREATE TABLE orders @on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE schema_migrations @on (v String) ENGINE = MergeTree ORDER BY v",
	} {
		execOK(t, db, env.SQL(s))
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	exclude := engine.WithDump(engine.DumpConfig{Exclude: []string{"schema_*"}})
	d, err := testEngine(t, env, db, fsys, exclude).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].Object != "orders" || len(d.Lock.Objects) != 1 || d.Partial {
		t.Errorf("want a full dump of orders, got %+v", d)
	}
	execOK(t, db, env.SQL("CREATE VIEW applied @on AS SELECT max(v) AS v FROM schema_migrations"))
	_, err = testEngine(t, env, db, fsys, exclude).Dump(ctx, "m")
	wantDumpRefused[*engine.ExcludedRefError](t, err, "applied → schema_migrations")
}

// TestPortableSourceNames: what still names the dumped database after a portable dump is
// refused or reported, and a dictionary of another server references nothing here.
func TestPortableSourceNames(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the classification does not depend on the topology")
	}
	if chtest.EagerDictionaries(t, env) {
		t.Skip("a dictionary of a server that does not exist cannot be created")
	}
	ctx := t.Context()
	db := chtest.Database(t, env)
	name := dbName(t, db)
	host := chtest.Scalar[string](t, db, "SELECT hostName()")
	dict := func(name, source string) string {
		return "CREATE DICTIONARY " + name + " (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(" + source +
			" USER 'default' PASSWORD 'modhouse')) LIFETIME(0) LAYOUT(FLAT())"
	}
	for _, s := range []string{
		"CREATE TABLE c (id UInt64, n String) ENGINE = MergeTree ORDER BY id",
		dict("local", "DB '"+name+"' TABLE 'c'"),
		dict("loopback", "HOST 'localhost' PORT 9000 DB '"+name+"' TABLE 'c'"),
		dict("self", "HOST '"+host+"' PORT 9000 DB '"+name+"' TABLE 'c'"),
		dict("remote", "HOST 'ch.invalid' PORT 9000 DB 'ref' TABLE 'c'"),
		dict("remote_query", "HOST 'ch.invalid' PORT 9000 QUERY 'SELECT id, n FROM ref.c'"),
		dict("remote_same", "HOST 'ch.invalid' PORT 9000 DB '"+name+"' TABLE 'c'"),
		"CREATE VIEW v AS SELECT dictGet('" + name + ".local', 'n', id) AS n, '" + name + "' AS lit FROM c",
	} {
		execOK(t, db, s)
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	_, err := testEngine(t, env, db, fsys, engine.WithDump(engine.DumpConfig{})).Dump(ctx, "m")
	wantDumpRefused[*engine.DatabaseNamedError](t, err, "local", "loopback", "self", "v", "dump.database_var")

	d, err := testEngine(t, env, db, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	kept := make([]string, 0, len(d.Portable.Kept))
	for _, k := range d.Portable.Kept {
		if k.Place != "source.user" {
			kept = append(kept, k.Object+" "+k.Place+" "+k.Value)
		}
	}
	slices.Sort(kept)
	want(t, "kept", kept, []string{"v text " + name})
	vars := make(map[string]string)
	for _, v := range d.Portable.Variables {
		if v.Place == "source.db" {
			vars[v.Object+" "+v.Name] = v.Value
		}
	}
	want(t, "databases of other servers", vars, map[string]string{"remote_same REMOTE_SAME_SOURCE_DB": name})
	here := []string{"local", "loopback", "self"}
	for _, f := range d.Files {
		own := strings.Contains(string(f.Content), "DB '${CH_DB}'")
		if f.Kind == "dict" && own != slices.Contains(here, f.Object) {
			t.Errorf("%s: ${CH_DB} as the database of the source: %v\n%s", f.Path, own, f.Content)
		}
	}
	for obj, refs := range map[string]string{
		"local": "c", "loopback": "c", "self": "c", "remote": "", "remote_query": "", "remote_same": "",
	} {
		if got := strings.Join(slices.Sorted(maps.Keys(d.Lock.Objects[obj].After)), ","); got != refs {
			t.Errorf("%s references %q, want %q", obj, got, refs)
		}
	}
	for _, f := range d.Files {
		if strings.Contains(strings.ReplaceAll(string(f.Content), "'"+name+"' AS lit", ""), name) {
			t.Errorf("%s names the dumped database:\n%s", f.Path, f.Content)
		}
	}
}

// TestPortableForeignDatabase: the database of another server never becomes the variable
// of the dumped one, also when the previous file says so; a text where no variable may
// stand is refused.
func TestPortableForeignDatabase(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the classification does not depend on the topology")
	}
	if chtest.EagerDictionaries(t, env) {
		t.Skip("a dictionary of a server that does not exist cannot be created")
	}
	ctx := t.Context()
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	dict := func(source string) string {
		return "CREATE DICTIONARY d (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'ch.invalid' PORT 9000 " +
			source + " USER 'default' PASSWORD 'x')) LIFETIME(0) LAYOUT(FLAT())"
	}
	db := chtest.Database(t, env)
	name := dbName(t, db)
	execOK(t, db, dict("DB '"+name+"' TABLE 'c'"))
	d, err := testEngine(t, env, db, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	// Installed in another database, the dictionary still reads the same one.
	other := chtest.Database(t, env)
	vars := engine.Vars{"CH_DB": dbName(t, other), "D_SOURCE_PASSWORD": "x"}
	for _, v := range d.Portable.Variables {
		if !v.Required {
			vars[v.Name] = v.Value
		}
	}
	if _, err := testEngine(t, env, other, withDump(fsys, d), engine.WithVars(vars)).InstallSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if got := chtest.Scalar[string](t, other, "SELECT create_table_query FROM system.tables WHERE name = 'd' "+
		"AND database = currentDatabase()"); !strings.Contains(got, "DB '"+name+"'") {
		t.Errorf("the installed dictionary reads another database: %s", got)
	}
	again, err := testEngine(t, env, db, withDump(fsys, d)).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "the second dump", string(again.Files[0].Content), string(d.Files[0].Content))

	stale := *d
	stale.Files = slices.Clone(d.Files)
	stale.Files[0].Content = []byte(strings.ReplaceAll(string(d.Files[0].Content), "${D_SOURCE_DB}", "${CH_DB}"))
	_, err = testEngine(t, env, db, withDump(fsys, &stale)).Dump(ctx, "m")
	wantDumpRefused[*engine.BindingConflictError](t, err, "source.db", "${CH_DB}")

	query := chtest.Database(t, env)
	execOK(t, query, "CREATE TABLE c (id UInt64, n String) ENGINE = MergeTree ORDER BY id")
	execOK(t, query, dict("QUERY 'SELECT id, n FROM "+dbName(t, query)+".c'"))
	_, err = testEngine(t, env, query, fsys).Dump(ctx, "m")
	wantDumpRefused[*engine.ForeignDatabaseError](t, err, "another server", ": d;")
}

// TestPortableSecondServer: a dictionary that reads the database of the same name on a
// second server reads it from the installed copy too.
func TestPortableSecondServer(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("needs a second server")
	}
	ctx := t.Context()
	db := chtest.Database(t, env)
	name := dbName(t, db)
	const second = 1
	there, err := sql.Open("clickhouse", env.ReplicaDSN(t, second, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = there.Close() })
	execOK(t, db, env.SQL("CREATE TABLE c @on (id UInt64, n String) ENGINE = MergeTree ORDER BY id"))
	execOK(t, db, "INSERT INTO c VALUES (1, 'here')")
	execOK(t, there, "INSERT INTO c VALUES (1, 'there')")
	execOK(t, db, env.SQL("CREATE DICTIONARY d @on (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'ch2' "+
		"PORT 9000 DB '"+name+"' TABLE 'c' USER 'default' PASSWORD 'modhouse')) LIFETIME(0) LAYOUT(FLAT())"))
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, db, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	other := chtest.Database(t, env)
	vars := engine.Vars{
		"CH_DB": dbName(t, other), "D_SOURCE_PASSWORD": "modhouse", "D_SOURCE_DB": name, "D_SOURCE_HOST": "ch2",
	}
	if _, err := testEngine(t, env, other, withDump(fsys, d), engine.WithVars(vars)).InstallSchema(ctx); err != nil {
		t.Fatal(err)
	}
	want(t, "value", chtest.Scalar[string](t, other, "SELECT dictGet('"+dbName(t, other)+".d', 'n', toUInt64(1))"), "there")
}

// keptDB is a database with two Kafka tables of one broker and a dictionary.
func keptDB(t *testing.T, env chtest.Env, second string) *engineDB {
	t.Helper()
	db := chtest.Database(t, env)
	name := dbName(t, db)
	for _, s := range []string{
		"CREATE TABLE c (id UInt64, n String) ENGINE = MergeTree ORDER BY id",
		"CREATE DICTIONARY d (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' PASSWORD " +
			"'modhouse' DB '" + name + "' TABLE 'c')) LIFETIME(0) LAYOUT(FLAT())",
		kafkaTable("q1", "a:9092", "dev.orders", "g"), kafkaTable("q2", second, "dev.returns", "g"),
	} {
		execOK(t, db, s)
	}

	return &engineDB{env: env, name: name, fs: func(files map[string]string) fstest.MapFS {
		out := fstest.MapFS{"m/module.yaml": file("")}
		for n, s := range files {
			out["m/schema/"+n+".sql"] = file(s)
		}

		return out
	}, dump: func(t *testing.T, fsys fstest.MapFS, vars engine.Vars) (*engine.Dump, error) {
		t.Helper()
		vars = maps.Clone(vars)
		if vars == nil {
			vars = engine.Vars{}
		}
		vars["CH_DB"] = name

		return testEngine(t, env, db, fsys, engine.WithVars(vars)).Dump(t.Context(), "m")
	}}
}

type engineDB struct {
	env  chtest.Env
	name string
	fs   func(files map[string]string) fstest.MapFS
	dump func(t *testing.T, fsys fstest.MapFS, vars engine.Vars) (*engine.Dump, error)
}

func kafkaTable(name, brokers, topic, group string) string {
	return "CREATE TABLE IF NOT EXISTS " + name + " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = '" +
		brokers + "', kafka_topic_list = '" + topic + "', kafka_group_name = '" + group +
		"', kafka_format = 'JSONEachRow'"
}

// TestPortableKeepsBindings (docs/spec/CLI.md, "Portable dump", previous files): the
// placeholders of the author are put back by their place, and refused where one variable
// cannot give the live values.
func TestPortableKeepsBindings(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the binding does not depend on the topology")
	}
	same := keptDB(t, env, "a:9092")
	differ := keptDB(t, env, "b:9092")
	variables := func(d *engine.Dump) []string {
		out := make([]string, 0, len(d.Portable.Variables))
		for _, v := range d.Portable.Variables {
			out = append(out, v.Object+" "+v.Place+" "+v.Name+"="+v.Value+map[bool]string{true: " required"}[v.Required])
		}
		slices.Sort(out)

		return out
	}
	t.Run("kept", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(map[string]string{
			// one variable at two tables, an expression, a group that became a variable
			"q1": "-- of ${TEAM}\n" + kafkaTable("q1", "${BROKERS}", "${TOPIC_PREFIX}orders", "${GROUP}"),
			"q2": kafkaTable("q2", "${BROKERS}", "dev.returns", "g"),
			"d": "CREATE DICTIONARY IF NOT EXISTS d (id UInt64, n String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER " +
				"'${DICT_USER}' PASSWORD '${DICT_PW}' DB '${CH_DB}' TABLE 'c')) LIFETIME(0) LAYOUT(FLAT())",
		}), engine.Vars{"TOPIC_PREFIX": "dev."})
		if err != nil {
			t.Fatal(err)
		}
		want(t, "variables", variables(d), []string{
			"d source.password DICT_PW= required", "d source.user DICT_USER=default",
			"q1 setting.kafka_broker_list BROKERS=a:9092", "q1 setting.kafka_group_name GROUP=g",
			"q1 setting.kafka_topic_list TOPIC_PREFIX=", "q2 setting.kafka_broker_list BROKERS=a:9092",
		})
		want(t, "dropped", d.Portable.Dropped, []engine.DroppedVariable{{Name: "TEAM", Object: "q1"}})
		kept := make([]string, 0, len(d.Portable.Kept))
		for _, k := range d.Portable.Kept {
			kept = append(kept, k.Object+" "+k.Place)
		}
		slices.Sort(kept)
		want(t, "kept", kept, []string{"q2 setting.kafka_group_name", "q2 setting.kafka_topic_list"})
		// What was dumped is what the dump of it keeps.
		again, err := same.dump(t, withDump(same.fs(nil), d), engine.Vars{"TOPIC_PREFIX": "dev."})
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range again.Files {
			want(t, f.Path, string(f.Content), string(d.Files[i].Content))
		}
	})
	t.Run("shared with files this dump does not write", func(t *testing.T) {
		t.Parallel()
		q1 := kafkaTable("q1", "${BROKERS}", "dev.orders", "g")
		for name, c := range map[string]struct {
			db       *engineDB
			conflict bool
		}{"one value": {same, false}, "two values": {differ, true}} {
			fsys := c.db.fs(map[string]string{"q1": q1})
			fsys["other/schema/q2.sql"] = file(kafkaTable("q2", "${BROKERS}", "${OTHER}returns", "g"))
			d, err := c.db.dump(t, fsys, nil)
			if c.conflict {
				wantDumpRefused[*engine.BindingConflictError](t, err, "q2 [setting.kafka_broker_list]", "${BROKERS}")
			} else if err != nil || slices.ContainsFunc(d.Files, func(f engine.DumpFile) bool { return f.Object == "q2" }) {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
	t.Run("a literal is not kept", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(map[string]string{"q1": kafkaTable("q1", "a:9092", "dev.orders", "g")}), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := variables(d); !slices.Contains(got, "q1 setting.kafka_broker_list Q1_KAFKA_BROKER_LIST=a:9092") {
			t.Errorf("variables %q", got)
		}
	})
	t.Run("a name only vars define", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(nil), engine.Vars{"Q1_KAFKA_BROKER_LIST": "b:9092"})
		if err != nil {
			t.Fatal(err)
		}
		if got := variables(d); !slices.Contains(got, "q1 setting.kafka_broker_list Q1_KAFKA_BROKER_LIST=a:9092") {
			t.Errorf("variables %q", got)
		}
	})
	t.Run("a reserved name", func(t *testing.T) {
		t.Parallel()
		// q2 stands for its own broker under the name q1 would get.
		d, err := same.dump(t, same.fs(map[string]string{
			"q2": kafkaTable("q2", "${Q1_KAFKA_BROKER_LIST}", "dev.returns", "g"),
		}), nil)
		if err != nil {
			t.Fatal(err)
		}
		got := variables(d)
		for _, w := range []string{
			"q1 setting.kafka_broker_list Q1_KAFKA_BROKER_LIST_2=a:9092",
			"q2 setting.kafka_broker_list Q1_KAFKA_BROKER_LIST=a:9092",
		} {
			if !slices.Contains(got, w) {
				t.Errorf("variables %q, want %s", got, w)
			}
		}
	})
	t.Run("two variables of one value", func(t *testing.T) {
		t.Parallel()
		d, err := same.dump(t, same.fs(map[string]string{
			"q1": kafkaTable("q1", "${N}", "dev.orders", "g"), "q2": kafkaTable("q2", "${M}", "dev.returns", "g"),
		}), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := variables(d); !slices.Contains(got, "q1 setting.kafka_broker_list N=a:9092") ||
			!slices.Contains(got, "q2 setting.kafka_broker_list M=a:9092") {
			t.Errorf("variables %q", got)
		}
	})
	for name, c := range map[string]struct {
		files map[string]string
		vars  engine.Vars
		want  []string
	}{
		"one variable, two values": {map[string]string{
			"q1": kafkaTable("q1", "${BROKERS}", "dev.orders", "g"), "q2": kafkaTable("q2", "${BROKERS}", "dev.returns", "g"),
		}, nil, []string{"q2", "setting.kafka_broker_list", "${BROKERS}"}},
		"an expression with another value": {map[string]string{
			"q1": kafkaTable("q1", "a:9092", "${TOPIC_PREFIX}orders", "g"),
		}, engine.Vars{"TOPIC_PREFIX": "prod."}, []string{"q1", "setting.kafka_topic_list"}},
		"an expression without a value": {map[string]string{
			"q1": kafkaTable("q1", "a:9092", "${TOPIC_PREFIX}orders", "g"),
		}, nil, []string{"q1", "setting.kafka_topic_list", "TOPIC_PREFIX"}},
		"alone and in an expression": {map[string]string{
			"q1": kafkaTable("q1", "a:9092", "${P}.orders", "${P}"),
		}, engine.Vars{"P": "dev"}, []string{"q1", "setting.kafka_group_name", "${P}"}},
		"a place that is gone": {map[string]string{
			"c": "CREATE TABLE IF NOT EXISTS c (id UInt64, n String) ENGINE = Distributed('${CLUSTER}', '${CH_DB}', 'x')",
		}, nil, []string{"c"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := differ.dump(t, differ.fs(c.files), c.vars)
			wantDumpRefused[*engine.BindingConflictError](t, err, c.want...)
		})
	}
}
