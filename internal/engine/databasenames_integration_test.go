//go:build integration

package engine_test

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestClusterTable: a view that names a table of its database in one argument of
// cluster() reads the database it is installed in, and two of them are the same.
func TestClusterTable(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("the cluster default of one server is enough")
	}
	ctx := t.Context()
	a, b := chtest.Database(t, env), chtest.Database(t, env)
	db := dbName(t, a)
	for _, q := range []string{
		"CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE VIEW a_text AS SELECT id FROM cluster('default', '" + db + ".orders')",
		"CREATE VIEW plain AS SELECT id FROM clusterAllReplicas('default', " + db + ".orders)",
	} {
		execOK(t, a, q)
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, a, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	want(t, "to check by hand", len(d.Portable.Unclassified), 0)
	if _, err := testEngine(t, env, b, withDump(fsys, d)).InstallSchema(ctx); err != nil {
		t.Fatal(explain(err))
	}
	execOK(t, a, "INSERT INTO orders VALUES (1)")
	execOK(t, b, "INSERT INTO orders VALUES (2)")
	for _, view := range []string{"a_text", "plain"} {
		want(t, view, chtest.Strings(t, b, "SELECT toString(id) FROM "+view), []string{"2"})
	}
	diffOK(t, a, b)
}

// TestAliasOfTheDatabase: a view whose alias is the name of the database it is installed
// in matches its schema.lock: after IN, in joinGet and as a further table of FROM a name
// is a table.
func TestAliasOfTheDatabase(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	a, b := chtest.Database(t, env), chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE t @on (id UInt64) ENGINE = @replicated(t) ORDER BY id",
		"CREATE TABLE ids @on (id UInt64) ENGINE = @replicated(ids) ORDER BY id",
		"CREATE VIEW v @on AS SELECT count() AS " + dbName(t, b) + " FROM t WHERE id IN (ids)",
		"CREATE VIEW w @on AS SELECT a.id AS " + dbName(t, b) + " FROM t AS a, ids WHERE a.id IN ids",
	} {
		execOK(t, a, env.SQL(q))
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, a, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testEngine(t, env, b, withDump(fsys, d)).InstallSchema(ctx); err != nil {
		t.Fatal(explain(err))
	}
	diffOK(t, a, b)
}

// TestDumpKeepsDatabaseByHand (docs/spec/CLI.md, "Portable dump"): the database variable
// the author wrote into the file stays in the next dumps, however the file is written, and
// the module is installed elsewhere with it. The name of the database needs quotes.
func TestDumpKeepsDatabaseByHand(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	var id [4]byte
	_, _ = rand.Read(id[:])
	db := "by-hand-" + hex.EncodeToString(id[:])
	_, a := chtest.NamedDatabase(t, env, db)
	b := chtest.Database(t, env)
	head := func(object string) string { return "CREATE " + object + " @on " }
	dict := func(query string) string {
		return "(id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER '${m.d.source.user}' PASSWORD '${m.d.source.password}' " +
			"QUERY " + query + ")) LIFETIME(0) LAYOUT(FLAT())"
	}
	for _, q := range []string{
		"CREATE TABLE log @on (id UInt64, env String) ENGINE = @replicated(log) ORDER BY id",
		"CREATE VIEW pv @on AS SELECT id FROM log WHERE env = {e:String}",
		"CREATE VIEW probe @on AS SELECT id FROM pv(e = 'shown')",
	} {
		execOK(t, a, env.SQL(q))
	}
	vars := func(database string) engine.Option {
		return engine.WithVars(engine.Vars{
			"CH_DB": database, "CH_PASSWORD": "modhouse", "ENV": "eu", "m.d.source.user": "default", "m.d.source.password": "modhouse",
		})
	}
	// The files of an author: the database in values, in remote() and in a call, next to
	// another variable, in a heredoc.
	files := map[string]string{
		"d": head("DICTIONARY d") + dict("$q$SELECT id FROM `${CH_DB}`.log\n  WHERE env = '${CH_DB}'$q$"),
		"v": head("VIEW v") + "(`env` String, `e` String, `id` UInt64) AS SELECT '${CH_DB}_x' AS env, concat('${ENV}', '${CH_DB}') " +
			"AS e, id FROM remote('127.0.0.1:9000', '${CH_DB}', 'log', 'default', '${CH_PASSWORD}')",
		"c": head("VIEW c") + "(`id` UInt64) AS SELECT id FROM pv(e = '${CH_DB}')",
		"r": head("VIEW r") + "(`id` UInt64) AS SELECT id FROM remote('127.0.0.1:9000', `${CH_DB}`.log, 'default', " +
			"'${CH_PASSWORD}') WHERE env != '${CH_DB}.t'",
		"a": head("VIEW a") + "(`id` UInt64) AS SELECT id FROM remote('127.0.0.1:9000', `${CH_DB}`, log, 'default', " +
			"'${CH_PASSWORD}')",
	}
	if strings.Contains(chtest.Scalar[string](t, a, "SHOW CREATE TABLE probe"), "[HIDDEN]") {
		delete(files, "c") // 26.11+ hides the argument: no dump writes it
	}
	execOK(t, a, env.SQL("DROP VIEW probe @on SYNC"))
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	for name, text := range files {
		text = env.SQL(text)
		fsys["m/schema/"+name+".sql"] = file(text)
		live := strings.NewReplacer("${CH_DB}", db, "${ENV}", "eu", "${CH_PASSWORD}", "modhouse", "${m.d.source.user}", "default",
			"${m.d.source.password}", "modhouse").Replace(text)
		execOK(t, a, live)
	}
	var first *engine.Dump
	for i := range 3 {
		d, err := testEngine(t, env, a, fsys, vars(db)).Dump(ctx, "m")
		if err != nil {
			t.Fatal(explain(err))
		}
		for _, u := range d.Portable.Unclassified {
			t.Errorf("to check by hand: %+v", u)
		}
		want(t, "dropped", len(d.Portable.Dropped), 0)
		for _, f := range d.Files {
			if strings.Contains(string(f.Content), db) || strings.Contains(d.Lock.Objects[f.Object].DDL, db) {
				t.Errorf("%s names %s:\n%s\n%s", f.Path, db, f.Content, d.Lock.Objects[f.Object].DDL)
			}
		}
		if i == 0 {
			first = d
		} else {
			for n, f := range d.Files {
				want(t, f.Path, string(f.Content), string(first.Files[n].Content))
			}
			want(t, "lock", string(d.Lock.Marshal()), string(first.Lock.Marshal()))
		}
		fsys = withDump(fsys, d)
	}
	if v := string(fsys["m/schema/v.sql"].Data); !strings.Contains(v, "'${ENV}'") || !strings.Contains(v, "'${CH_DB}_x'") {
		t.Errorf("the view lost a variable:\n%s", v)
	}
	if _, err := testEngine(t, env, b, fsys, vars(dbName(t, b))).InstallSchema(ctx); err != nil {
		t.Fatal(explain(err))
	}
}

// TestDumpRefusesToLoseDatabase: where the object is not the one of the file any more,
// the dump does not write the name of its source in place of the variable of the author.
// A file with only the variables every dump writes is no reason to refuse.
func TestDumpRefusesToLoseDatabase(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	a := chtest.Database(t, env)
	db := dbName(t, a)
	for _, q := range []string{
		"CREATE TABLE log @on (id UInt64, env String) ENGINE = @replicated(log) ORDER BY id SAMPLE BY id",
		// a table called as its database: the qualifier of the column stays
		"CREATE TABLE " + db + " @on (id UInt64) ENGINE = @replicated(own) ORDER BY id",
		"CREATE VIEW q @on AS SELECT " + db + ".id FROM " + db + "." + db,
		"CREATE VIEW v @on AS SELECT id, '" + db + "' AS env FROM log",
	} {
		execOK(t, a, env.SQL(q))
	}
	execOK(t, a, env.SQL("CREATE VIEW w @on AS SELECT id, '"+db+"_x' AS env FROM log SAMPLE 0.1"))
	dump := func(object, sql string) (*engine.Dump, error) {
		//nolint:contextcheck // the engine lives as long as the test
		return testEngine(t, env, a, fstest.MapFS{
			"m/module.yaml": file(""), "m/schema/" + object + ".sql": file(env.SQL(sql)),
			"m/schema/q.sql": file("CREATE VIEW q AS SELECT " + db + ".id FROM ${CH_DB}." + db),
		}, engine.WithVars(engine.Vars{"CH_DB": db, "RATIO": "0.1"})).Dump(ctx, "m")
	}
	const columns = " @on (`id` UInt64, `env` String) AS SELECT "
	for _, c := range []struct{ name, object, sql string }{
		{"another query", "v", "CREATE VIEW v" + columns + "id, '${CH_DB}' AS env FROM log LIMIT 1"},
		{"another value", "v", "CREATE VIEW v" + columns + "id + 1 AS id, '${CH_DB}' AS env FROM log"},
		{"without the columns the server shows", "v", "CREATE VIEW v @on AS SELECT id, '${CH_DB}' AS env FROM log"},
		{"a variable of no value", "v", "CREATE VIEW v" + columns + "id, '${CH_DB}' AS env FROM log WHERE ${NONE}"},
		{"a part of a value", "w", "CREATE VIEW w" + columns + "id, '${CH_DB}_x' AS env FROM log"},
		{"a variable where no name may stand", "w", "CREATE VIEW w" + columns +
			"id, '${CH_DB}_x' AS env FROM log SAMPLE ${RATIO}"},
	} {
		t.Log(c.name)
		_, err := dump(c.object, c.sql)
		wantDumpRefused(t, err, c.object+" [${CH_DB}]")
	}
	// a setting the object does not have any more is not a reason to lose the variable
	execOK(t, a, env.SQL("CREATE TABLE s @on (id UInt64, env String DEFAULT '"+db+"') ENGINE = @replicated(s) ORDER BY id"))
	_, err := dump("s", "CREATE TABLE s @on (`id` UInt64, `env` String DEFAULT '${CH_DB}') ENGINE = @replicated(s) "+
		"ORDER BY id SETTINGS index_granularity = 8192, merge_with_ttl_timeout = 3600")
	wantDumpRefused(t, err, "s [${CH_DB}]")

	d, err := dump("v", "CREATE VIEW v AS SELECT id, '"+db+"' AS env FROM ${CH_DB}.log WHERE '${NONE}' = ''")
	if err != nil {
		t.Fatalf("no variable of the author for the database: %v", err)
	}
	want(t, "files", len(d.Files), 6)
}

// TestSchemaInstallNeedsNoStateMacro: the macros of the engine of the state tables are no
// requirement of schema install and render, which create none.
func TestSchemaInstallNeedsNoStateMacro(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("only a cluster has a replicated engine for the state tables")
	}
	ctx := t.Context()
	db := chtest.Database(t, env)
	fsys := fstest.MapFS{"m/schema/t.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64) " +
		"ENGINE = @replicated(t) ORDER BY id"))}
	fsys = withLocks(t, env, fsys, func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return testEngine(t, env, db, fsys)
	})
	eng := testEngine(t, env, db, fsys, engine.WithTopology(engine.Topology{
		Cluster: "{cluster}", StateEngine: "ReplicatedMergeTree('/x/{no_such_macro}/{table}', '{replica}')",
	}))
	var missing *engine.PreflightError
	if _, err := eng.Install(ctx); !errors.As(err, &missing) || !strings.Contains(err.Error(), "no_such_macro") {
		t.Errorf("install: want the missing macro, got %v", err)
	}
	if _, err := eng.Render(ctx); err != nil {
		t.Errorf("render: %v", explain(err))
	}
	if _, err := eng.InstallSchema(ctx); err != nil {
		t.Errorf("schema install: %v", explain(err))
	}
}
