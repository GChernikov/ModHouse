//go:build integration

package engine_test

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestClusterDatabase (docs/spec/CLI.md, "Portable dump"): a database read through a
// cluster is a variable of that cluster and database, also where it is called like the
// dumped one: the target environment says which database it is there.
func TestClusterDatabase(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("the cluster default of one server is enough")
	}
	ctx := t.Context()
	source, other := chtest.Database(t, env), chtest.Database(t, env)
	target, remote := chtest.Database(t, env), chtest.Database(t, env)
	for row, db := range map[string]*sql.DB{"1": source, "2": other, "3": target, "4": remote} {
		if db != target {
			execOK(t, db, "CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id")
			execOK(t, db, "INSERT INTO orders VALUES ("+row+")")
		}
	}
	own, foreign := dbName(t, source), dbName(t, other)
	for _, q := range []string{
		"CREATE VIEW a_text AS SELECT id FROM cluster('default', '" + own + ".orders')",
		"CREATE VIEW b_name AS SELECT id FROM clusterAllReplicas('default', " + own + ".orders)",
		"CREATE VIEW c_args AS SELECT id FROM cluster('default', '" + own + "', 'orders')",
		"CREATE VIEW d_other AS SELECT id FROM cluster('default', '" + foreign + ".orders')",
	} {
		execOK(t, source, q)
	}
	files := func(d *engine.Dump) string {
		var b strings.Builder
		for _, f := range d.Files {
			b.WriteString(string(f.Content) + d.Lock.Objects[f.Object].DDL + "\n")
		}

		return b.String()
	}
	dump := func(db *sql.DB, fsys fstest.MapFS, opts ...engine.Option) *engine.Dump {
		t.Helper()
		//nolint:contextcheck // the engine lives as long as the test
		d, err := testEngine(t, env, db, fsys, opts...).Dump(ctx, "m")
		if err != nil {
			t.Fatal(explain(err))
		}
		want(t, "to check by hand", len(d.Portable.Unclassified), 0)

		return d
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	first := dump(source, fsys)
	ownVar, foreignVar := "${m.cluster.default."+own+"}", "${m.cluster.default."+foreign+"}"
	text := files(first)
	want(t, "the variable of "+own, strings.Count(text, ownVar), 6)
	want(t, "the variable of "+foreign, strings.Count(text, foreignVar), 2)
	if rest := strings.NewReplacer(ownVar, "", foreignVar, "").Replace(text); strings.Contains(rest, own) ||
		strings.Contains(rest, foreign) {
		t.Errorf("a name of the source is left:\n%s", text)
	}
	fsys = withDump(fsys, first)
	want(t, "the second dump", files(dump(source, fsys)), text)

	// A view that reads another database now gets its variable.
	execOK(t, source, "CREATE OR REPLACE VIEW c_args AS SELECT id FROM cluster('default', '"+foreign+"', 'orders')")
	want(t, "the variable of "+foreign+" of a changed view",
		strings.Count(files(dump(source, fsys)), foreignVar), 4)
	execOK(t, source, "CREATE OR REPLACE VIEW c_args AS SELECT id FROM cluster('default', '"+own+"', 'orders')")

	// One variable has one value, in the files of another module too.
	execOK(t, source, "CREATE VIEW k_other AS SELECT id FROM cluster('default', '"+foreign+".orders')")
	shared := maps.Clone(fsys)
	shared["k/module.yaml"] = file("")
	shared["k/schema/k_other.sql"] = file("CREATE VIEW k_other AS SELECT id FROM cluster('default', '" + ownVar + ".orders')")
	_, err := testEngine(t, env, source, shared).Dump(ctx, "m")
	wantDumpRefused(t, err, "k_other [cluster.default."+foreign+"]")
	execOK(t, source, "DROP VIEW k_other SYNC")

	// In the target the database called like the source is another one, and the other is
	// the target itself.
	vars := engine.WithVars(engine.Vars{
		"CH_DB":                         dbName(t, target),
		strings.Trim(ownVar, "${}"):     dbName(t, remote),
		strings.Trim(foreignVar, "${}"): dbName(t, target),
	})
	if _, err := testEngine(t, env, target, fsys, vars).InstallSchema(ctx); err != nil {
		t.Fatal(explain(err))
	}
	execOK(t, target, "INSERT INTO orders VALUES (3)")
	for view, row := range map[string]string{"a_text": "4", "b_name": "4", "c_args": "4", "d_other": "3"} {
		want(t, view, strings.Join(chtest.Strings(t, target, "SELECT toString(id) FROM "+view), ","), row)
	}
	// A dump of the target keeps the names of the variables.
	want(t, "the dump of the target", files(dump(target, fsys, vars)), text)

	// The author says that it is the database of the module: the next dump keeps it, and
	// writes it for another object that reads the same database of the same cluster.
	for path, f := range fsys {
		if path != "m/schema.lock" {
			fsys[path] = file(strings.ReplaceAll(string(f.Data), ownVar, "${CH_DB}"))
		}
	}
	execOK(t, source, "CREATE VIEW e_new AS SELECT id FROM cluster('default', '"+own+".orders')")
	byHand := dump(source, fsys)
	want(t, "by hand", strings.Count(files(byHand), "${CH_DB}"), 8)
	want(t, "of the dump", strings.Count(files(byHand), ownVar), 0)
	want(t, "dropped", len(byHand.Portable.Dropped), 0)
	fsys = withDump(fsys, byHand)

	// It is not the database of the module any more.
	execOK(t, source, "CREATE OR REPLACE VIEW a_text AS SELECT id FROM cluster('default', '"+foreign+".orders')")
	_, err = testEngine(t, env, source, fsys).Dump(ctx, "m")
	wantDumpRefused(t, err, "a_text [cluster.default."+foreign+"]")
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
