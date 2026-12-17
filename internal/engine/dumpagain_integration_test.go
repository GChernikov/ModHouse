//go:build integration

package engine_test

import (
	"database/sql"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// dumpedFile is the file of d at path.
func dumpedFile(d *engine.Dump, path string) engine.DumpFile {
	for _, f := range d.Files {
		if f.Path == path {
			return f
		}
	}

	return engine.DumpFile{}
}

// TestDumpOfChangedObject (docs/spec/CLI.md, "schema dump", "Run again"): an object that
// changed is written anew with the variables of its file that have an address, and with
// those the dump writes itself.
func TestDumpOfChangedObject(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the files do not depend on the topology")
	}
	other, db := chtest.Database(t, env), chtest.Database(t, env) // db is dropped first
	name := dbName(t, db)
	// a server that loads dictionaries at CREATE (config eager) reads their source
	execOK(t, other, "CREATE TABLE orders (id UInt64, n UInt64, amount UInt64) ENGINE = MergeTree ORDER BY id")
	const queue = "CREATE TABLE queue (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = 'k:9092', " +
		"kafka_topic_list = 'dev.events', kafka_group_name = 'g', kafka_format = 'JSONEachRow', kafka_num_consumers = 1"
	dict := func(query string) string {
		return "CREATE OR REPLACE DICTIONARY d (id UInt64, n UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' QUERY '" + query + "')) LIFETIME(0) LAYOUT(FLAT())"
	}
	far := func(column string) string {
		return "CREATE OR REPLACE DICTIONARY far (id UInt64, " + column + " UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" +
			"HOST '127.0.0.1' PORT 9000 USER 'default' PASSWORD 'modhouse' DB '" + dbName(t, other) + "' TABLE 'orders')) LIFETIME(0) LAYOUT(FLAT())"
	}
	for _, q := range []string{
		"CREATE TABLE orders (id UInt64, n UInt64) ENGINE = MergeTree ORDER BY id", queue,
		dict("SELECT id, 1 AS n FROM " + name + ".orders"), far("n"),
		"CREATE VIEW c AS SELECT id FROM cluster('default', '" + name + ".orders')",
	} {
		execOK(t, db, q)
	}
	vars := engine.WithVars(engine.Vars{"CH_DB": name, "PREFIX": "dev."})
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	dump := func() *engine.Dump {
		t.Helper()
		d, err := testEngine(t, env, db, fsys, vars).Dump(t.Context(), "m")
		if err != nil {
			t.Fatal(explain(err))
		}
		fsys = withDump(fsys, d)

		return d
	}
	dump()
	for path, names := range map[string][]string{
		"m/schema/queue.sql": {
			"'${m.queue.setting.kafka_broker_list}'", "'${BROKERS}'",
			"'${m.queue.setting.kafka_topic_list}'", "'${PREFIX}events'", "kafka_num_consumers = 1", "kafka_num_consumers = ${N}",
		},
		"m/schema/far.sql": {"'${m.far.source.db}'", "'${WAREHOUSE}'"},
		"m/schema/c.sql":   {"${m.cluster.default." + name + "}", "${CH_DB}"},
	} {
		text := string(fsys[path].Data)
		if fsys[path] = file(strings.NewReplacer(names...).Replace(text)); string(fsys[path].Data) == text {
			t.Fatalf("%s has not the variables of a dump:\n%s", path, text)
		}
	}
	for _, q := range []string{
		"DROP TABLE queue SYNC",
		strings.Replace(strings.Replace(queue, "(id UInt64)", "(id UInt64, at DateTime)", 1), ", kafka_num_consumers = 1", "", 1),
		dict("SELECT id, n FROM " + name + ".orders"), far("amount"),
		"CREATE OR REPLACE VIEW c AS SELECT id, n FROM cluster('default', '" + name + ".orders')",
	} {
		execOK(t, db, q)
	}
	d := dump()
	for path, parts := range map[string][]string{
		"queue.sql": {"`at` DateTime", "'${BROKERS}'", "'${PREFIX}events'", "'${m.queue.setting.kafka_group_name}'"},
		"d.sql":     {"SELECT id, n FROM ${CH_DB}.orders"},
		"far.sql":   {"`amount` UInt64", "DB '${WAREHOUSE}'"},
		"c.sql":     {"`n` UInt64", "'${CH_DB}.orders'"},
	} {
		f := dumpedFile(d, path)
		for _, part := range parts {
			if f.Verbatim || !strings.Contains(string(f.Content), part) {
				t.Errorf("%s has no %s:\n%s", path, part, f.Content)
			}
		}
	}
	want(t, "dropped", d.Portable.Dropped, []engine.Dropped{{Name: "N", Object: "queue"}})
	for _, f := range dump().Files {
		want(t, f.Path+" kept", f.Verbatim, true)
	}
}

// TestDumpNamesNoSource: what a dump must not take for a name it knows, and what it says of
// the names it keeps.
func TestDumpNamesNoSource(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the files do not depend on the topology")
	}
	db, other := chtest.Database(t, env), chtest.Database(t, env)
	name := dbName(t, db)
	execOK(t, other, "CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id")
	for _, q := range []string{
		"CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE idx (a UInt64, b UInt64, c UInt64, INDEX cluster (a, b, c) TYPE minmax GRANULARITY 1) " +
			"ENGINE = MergeTree ORDER BY a",
		"CREATE VIEW c AS SELECT id FROM cluster('default', '" + name + ".orders')",
		"CREATE VIEW r AS SELECT id FROM cluster('default', merge('" + dbName(t, other) + "', '^orders$'))",
		"CREATE VIEW o AS SELECT id FROM " + dbName(t, other) + ".orders",
	} {
		execOK(t, db, q)
	}
	dump := func(module string, fsys fstest.MapFS, vars engine.Vars) (*engine.Dump, error) {
		t.Helper()
		vars["CH_DB"] = name

		return testEngine(t, env, db, fsys, engine.WithVars(vars)).Dump(t.Context(), module)
	}
	// A module whose name needs escapes: its own variable is told by its parts.
	fsys := fstest.MapFS{"my-shop/module.yaml": file("")}
	d, err := dump("my-shop", fsys, engine.Vars{})
	if err != nil {
		t.Fatal(explain(err))
	}
	if f := string(dumpedFile(d, "idx.sql").Content); !strings.Contains(f, "(a, b, c)") || strings.Contains(f, "${") {
		t.Errorf("the index called cluster:\n%s", f)
	}
	auto := "my-2Dshop.cluster.default." + name
	if f := string(dumpedFile(d, "c.sql").Content); !strings.Contains(f, "'${"+auto+"}.orders'") {
		t.Errorf("the cluster:\n%s", f)
	}
	checks := func(d *engine.Dump) {
		t.Helper()
		if u := d.Portable.Unclassified; len(u) != 1 || u[0].Object != "r" || !strings.Contains(u[0].Reason, "another server") {
			t.Errorf("to check by hand: %+v", u)
		}
		n := 0
		for _, dep := range d.Portable.Dependencies {
			if dep.Kind == "database" && dep.Name == dbName(t, other) && dep.Object == "o" {
				n++
			}
		}
		want(t, "the other database", n, 1)
	}
	checks(d)
	fsys = withDump(fsys, d)
	again, err := dump("my-shop", fsys, engine.Vars{})
	if err != nil {
		t.Fatal(explain(err))
	}
	checks(again) // told again of a file left as it is
	for _, f := range again.Files {
		want(t, f.Path+" kept", f.Verbatim, true)
	}

	// vars give the variable of the dump another database.
	_, err = dump("my-shop", fsys, engine.Vars{auto: "elsewhere"})
	wantDumpRefused(t, err, "c [cluster.default."+name+"]", "has another value")
	_, err = dump("my-shop", fstest.MapFS{"my-shop/module.yaml": file("")}, engine.Vars{auto: "elsewhere"})
	wantDumpRefused(t, err, "c [cluster.default."+name+"]", "has another value")

	const head = "CREATE OR REPLACE VIEW c (`id` UInt64) AS SELECT id FROM "
	for text, refused := range map[string]string{
		"cluster('default', '${WH}.${T}')":                        "c [${T}]",
		"cluster('default', '${NONE}.orders')":                    "c [${NONE}]",
		"cluster('default', '${ELSE}.orders')":                    "c [cluster.default.${ELSE}]",
		"cluster('default', '${WH}.orders')":                      "",
		"cluster('default', '${WH}.orders') -- not for ${NOBODY}": "",
		"cluster('${CL}', '${WH}.orders')":                        "",
	} {
		fsys["my-shop/schema/c.sql"] = file(head + text)
		d, err := dump("my-shop", fsys, engine.Vars{"WH": name, "ELSE": "elsewhere", "CL": "default"})
		if refused != "" {
			wantDumpRefused(t, err, refused)

			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", text, explain(err))
		}
		if f := dumpedFile(d, "c.sql"); !f.Verbatim || !strings.Contains(d.Lock.Objects["c"].DDL, "'${WH}.orders'") {
			t.Errorf("%s:\n%s\n%s", text, f.Content, d.Lock.Objects["c"].DDL)
		}
	}
}

// TestDumpOfAuthorsFile: a file that is the live object is not kept where it names the
// database of a cluster, nor taken with a credential in clear.
func TestDumpOfAuthorsFile(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the files do not depend on the topology")
	}
	db := chtest.Database(t, env)
	name := dbName(t, db)
	const (
		address = "http://localhost:1/a.csv"
		source  = "'127.0.0.1:9000', 'default', 't', 'default', "
	)
	secret := "s3cr3t" + name // no password of the server
	for _, q := range []string{
		"CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE VIEW c AS SELECT id FROM cluster('default', '" + name + ".orders')",
		"CREATE VIEW l AS SELECT id FROM orders",
		"CREATE TABLE feed (id UInt64) ENGINE = URL('" + address + "', 'CSV')",
		"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' PASSWORD 'modhouse' " +
			"DB '" + name + "' TABLE 'orders')) LIFETIME(0) LAYOUT(FLAT())",
		"CREATE VIEW far (id UInt64) AS SELECT id FROM remote(" + source + "'" + secret + "')",
	} {
		execOK(t, db, q)
	}
	dump := func(files map[string]string, vars engine.Vars) (*engine.Dump, error) {
		t.Helper()
		vars["CH_DB"] = name
		fsys := fstest.MapFS{"m/module.yaml": file("")}
		for object, text := range files {
			fsys["m/schema/"+object+".sql"] = file(text)
		}

		return testEngine(t, env, db, fsys, engine.WithVars(vars)).Dump(t.Context(), "m")
	}
	far := func(password string) string {
		return "CREATE VIEW far (`id` UInt64) AS SELECT id FROM remote(" + source + "'" + password + "')"
	}
	files := map[string]string{
		"c":    "CREATE VIEW c (`id` UInt64) AS SELECT id FROM cluster('default', '" + name + ".orders')",
		"l":    "CREATE VIEW l ON CLUSTER '${NOWHERE}' (`id` UInt64) AS SELECT id FROM " + name + ".orders",
		"feed": "CREATE TABLE feed (`id` UInt64) ENGINE = URL('" + address + "', 'CSV')",
		"far":  far("${PW}"),
	}
	d, err := dump(files, engine.Vars{"PW": secret})
	if err != nil {
		t.Fatal(explain(err))
	}
	for path, kept := range map[string]bool{"c.sql": false, "l.sql": false, "feed.sql": true, "far.sql": true} {
		f := dumpedFile(d, path)
		want(t, path+" kept", f.Verbatim, kept)
		if text := string(f.Content) + d.Lock.Objects[f.Object].DDL; strings.Contains(
			strings.ReplaceAll(text, "cluster.default."+name, ""), name) {
			t.Errorf("%s names its source or a secret:\n%s", path, text)
		}
	}
	if l := d.Lock.Objects["feed"].DDL; !strings.Contains(l, address) {
		t.Errorf("the lock has not the address: %s", l)
	}
	// The password of a variable reached no formatter of the server.
	execOK(t, db, "SYSTEM FLUSH LOGS")
	want(t, "the secret in the query log", chtest.Strings(t, db, "SELECT toString(count()) FROM system.query_log WHERE "+
		"event_date >= yesterday() AND position(query, '"+secret+"') > 0 AND positionCaseInsensitive(query, 'formatQuery') > 0 "+
		"AND position(query, 'query_log') = 0"), []string{"0"})

	dict := "CREATE DICTIONARY d (`id` UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' PASSWORD 'modhouse' " +
		"DB '${CH_DB}' TABLE 'orders')) LIFETIME(0) LAYOUT(FLAT())"
	_, err = dump(map[string]string{"d": dict, "far": far("${PW}")}, engine.Vars{"PW": secret})
	wantDumpRefused(t, err, "d [source.password]", "credential in clear")
	_, err = dump(map[string]string{"feed": "CREATE TABLE feed (`id` UInt64) ENGINE = URL('" + address + "?token=1', 'CSV')"},
		engine.Vars{})
	wantDumpRefused(t, err, "feed [engine.0]", "credential in clear")
	_, err = dump(map[string]string{"far": far(secret)}, engine.Vars{})
	wantDumpRefused(t, err, "far [", "credential in clear")
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "modhouse'") {
		t.Errorf("the error shows the secret: %v", err)
	}
}

// TestDumpSharedByModules: a variable of two modules that stands for two databases of a
// cluster, in the file of the module that is not dumped.
func TestDumpSharedByModules(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the files do not depend on the topology")
	}
	db, a, b := chtest.Database(t, env), chtest.Database(t, env), chtest.Database(t, env)
	view := func(object, database string) string {
		return "CREATE VIEW " + object + " (`id` UInt64) AS SELECT id FROM cluster('default', '" + database + ".orders')"
	}
	for _, d := range []*sql.DB{a, b} {
		execOK(t, d, "CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id")
	}
	execOK(t, db, view("mine", dbName(t, a)))
	execOK(t, db, view("other", dbName(t, b)))
	dump := func(other string) error {
		_, err := testEngine(t, env, db, fstest.MapFS{
			"m/module.yaml": file(""), "m/schema/mine.sql": file(view("mine", "${WH}")),
			"k/module.yaml": file(""), "k/schema/other.sql": file(view("other", other)),
		}, engine.WithVars(engine.Vars{"CH_DB": dbName(t, db), "WH": dbName(t, a), "WH2": dbName(t, b)})).Dump(t.Context(), "m")

		return err
	}
	wantDumpRefused(t, dump("${WH}"), "other [cluster.default.orders]", "${WH}")
	if err := dump("${WH2}"); err != nil {
		t.Error(explain(err))
	}
}

// TestDumpOmitsReplicaArgs: a table that leaves its replica arguments to the server keeps
// the database variable its author wrote.
func TestDumpOmitsReplicaArgs(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("a replicated engine needs the cluster")
	}
	db := chtest.Database(t, env)
	name := dbName(t, db)
	execOK(t, db, env.SQL("CREATE TABLE t @on (id UInt64, env String DEFAULT '"+name+"') ENGINE = ReplicatedMergeTree ORDER BY id"))
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	opts := []engine.Option{
		engine.WithVars(engine.Vars{"CH_DB": name}),
		engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", ReplicatedArgs: "omit"}),
	}
	for i := range 3 {
		d, err := testEngine(t, env, db, fsys, opts...).Dump(t.Context(), "m")
		if err != nil {
			t.Fatal(explain(err))
		}
		text := string(d.Files[0].Content)
		if !strings.Contains(text, "ENGINE = ReplicatedMergeTree\n") {
			t.Fatalf("the arguments are not left out:\n%s", text)
		}
		want(t, "kept", d.Files[0].Verbatim, i > 0)
		fsys = withDump(fsys, d)
		fsys["m/schema/t.sql"] = file(strings.ReplaceAll(text, "'"+name+"'", "'${CH_DB}'"))
	}
	if err := testEngine(t, env, db, fsys, opts...).CheckSchemaLock(t.Context()); err != nil {
		t.Error(explain(err))
	}
}
