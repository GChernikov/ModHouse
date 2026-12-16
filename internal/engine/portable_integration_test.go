//go:build integration

package engine_test

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestPortableDump (docs/spec/CLI.md, "schema dump", --portable): a database made by
// another tool, dumped with no history. The password the server hides and the address of
// a broker become variables named after the object and the place (a password required,
// an address with its value), the database of a local dictionary the database variable,
// a cluster a dependency, an engine the dump does not know an object to check; no file
// holds '[HIDDEN]'. A plain install of the module into another database with the values
// of that environment gives the same objects, and the dictionary loads there with its
// password (dictGet).
func TestPortableDump(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the classification does not depend on the topology")
	}
	ctx := t.Context()
	secret := "t0k3n" + strconv.FormatInt(time.Now().UnixNano(), 36) // to find in the query log
	src := chtest.Database(t, env)
	db := dbName(t, src)
	for _, s := range []string{
		"CREATE TABLE countries (id UInt64, name String) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO countries VALUES (1, 'fr')",
		"CREATE DICTIONARY dict_countries (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' DB '" + db + "' TABLE 'countries')) LIFETIME(0) LAYOUT(FLAT())",
		"CREATE TABLE events_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', " +
			"kafka_topic_list = 'events', kafka_group_name = 'g', kafka_format = 'JSONEachRow', " +
			"kafka_sasl_mechanism = 'PLAIN', kafka_sasl_username = 'u', kafka_sasl_password = 'secret', " +
			"kafka_security_protocol = 'sasl_plaintext'",
		"CREATE TABLE countries_all (id UInt64, name String) ENGINE = Distributed('default', '" + db +
			"', 'countries')",
		"CREATE TABLE kv (k UInt64, v String) ENGINE = EmbeddedRocksDB PRIMARY KEY k",
		"CREATE TABLE feed (id UInt64) ENGINE = URL('http://u:pw_" + secret + "@localhost:1/x?token=" + secret + "', CSV)",
		// a quote in the query and a ${ that is the server's text, not a placeholder
		"CREATE TABLE feed_q (id UInt64) ENGINE = URL('http://localhost:1/z?q=it''s&t=${X}&token=" + secret + "', CSV)",
	} {
		execOK(t, src, s)
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	vars := engine.Vars{"CH_DB": db}
	newEngine := func(conn *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
		return testEngine(t, env, conn, fsys, engine.WithVars(vars), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	d, err := newEngine(src, fsys, vars).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	p := d.Portable
	got := make([]string, 0, len(p.Variables))
	for _, v := range p.Variables {
		got = append(got, v.Name+"="+v.Value+map[bool]string{true: " required"}[v.Required])
	}
	want := []string{
		"m.dict_countries.source.password= required", "m.dict_countries.source.user=default",
		"m.events_queue.setting.kafka_broker_list=kafka:9092", "m.events_queue.setting.kafka_group_name=g",
		"m.events_queue.setting.kafka_sasl_password= required", "m.events_queue.setting.kafka_topic_list=events",
		"m.feed.engine.0= required", "m.feed_q.engine.0= required",
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("variables %q, want %q", got, want)
	}
	if len(p.Unclassified) != 1 || p.Unclassified[0].Object != "kv" {
		t.Errorf("to check by hand %+v", p.Unclassified)
	}
	if len(p.Dependencies) != 1 || p.Dependencies[0].Kind != "cluster" || p.Dependencies[0].Name != "default" {
		t.Errorf("dependencies %+v", p.Dependencies)
	}
	for _, f := range d.Files {
		if c := string(f.Content); strings.Contains(c, "[HIDDEN]") || strings.Contains(c, db) || strings.Contains(c, secret) {
			t.Errorf("%s holds a hidden value or the dumped database:\n%s", f.Path, c)
		}
	}
	for name, o := range d.Lock.Objects {
		if strings.Contains(o.DDL, secret) {
			t.Errorf("the lock entry of %s holds the secret: %s", name, o.DDL)
		}
	}

	// Another environment: its database, the password, the broker.
	target := chtest.Database(t, env)
	tvars := engine.Vars{
		"CH_DB": dbName(t, target), "m.dict_countries.source.password": "modhouse",
		"m.dict_countries.source.user": "default", "m.events_queue.setting.kafka_broker_list": "kafka:9092",
		"m.events_queue.setting.kafka_topic_list": "events", "m.events_queue.setting.kafka_group_name": "g",
		"m.events_queue.setting.kafka_sasl_password": "secret",
		"m.feed.engine.0":   "http://u:pw_" + secret + "@localhost:2/y?token=" + secret, // another address
		"m.feed_q.engine.0": "http://localhost:1/z?q=it's&token=" + secret,
	}
	module := withDump(fsys, d)
	if _, err := newEngine(target, module, tvars).Install(ctx); err != nil {
		t.Fatalf("install of the portable dump: %v", err)
	}
	// The same objects; feed and feed_q point elsewhere, as the target wants.
	rep, err := engine.Diff(ctx, src, target)
	if err != nil || len(rep.OnlySource)+len(rep.OnlyTarget) > 0 || len(rep.Different) != 2 ||
		rep.Different[0].Object != "feed" || !strings.Contains(rep.Different[0].Diff, "localhost:2/y") ||
		rep.Different[1].Object != "feed_q" {
		t.Errorf("the source and the installed dump differ: %+v %v", rep, err)
	}
	for _, d := range rep.Different {
		if strings.Contains(d.Diff+d.Source+d.Target, secret) {
			t.Errorf("the diff of %s shows the token: %s", d.Object, d.Diff)
		}
	}
	// schema.lock checks the address of the URL, not its secrets.
	if err := newEngine(target, module, tvars).CheckSchemaLock(ctx); err != nil {
		t.Errorf("the lock with the address of the target: %v", err)
	}
	wrong := maps.Clone(tvars)
	wrong["m.feed.engine.0"] = "http://u:pw_" + secret + "@localhost:3/y?token=" + secret
	if err := newEngine(target, module, wrong).CheckSchemaLock(ctx); err == nil {
		t.Errorf("the lock accepts another address of the URL")
	}
	// The secret of the URL reached no formatter of the server (25.x shows it in SHOW CREATE).
	execOK(t, src, "SYSTEM FLUSH LOGS")
	if n := chtest.Strings(t, src, "SELECT count() FROM system.query_log WHERE event_date >= yesterday() AND "+
		"position(query, '"+secret+"') > 0 AND (positionCaseInsensitive(query, 'formatQuery') > 0 OR "+
		"positionCaseInsensitive(query, 'EXPLAIN') > 0)"); len(n) != 1 || n[0] != "0" {
		t.Errorf("the secret of the URL in the query log of the formatter: %v", n)
	}
	execOK(t, target, "INSERT INTO countries VALUES (1, 'fr')")
	// A server that loads dictionaries at CREATE (config eager) loaded it empty.
	execOK(t, target, "SYSTEM RELOAD DICTIONARY dict_countries")
	if name := chtest.Strings(t, target, "SELECT dictGet('"+dbName(t, target)+".dict_countries', 'name', toUInt64(1))"); len(name) != 1 || name[0] != "fr" {
		t.Errorf("dictGet in the installed dump: %q", name)
	}
}

// TestPortableDumpHiddenViewArg: on a release that hides the argument of a call of a
// parameterised view (26.11+), a portable dump refuses rather than write a file whose
// install would pass '[HIDDEN]' (dump_refused), and writes nothing. Skipped where the
// server shows the argument.
func TestPortableDumpHiddenViewArg(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough")
	}
	src := chtest.Database(t, env)
	execOK(t, src, "CREATE VIEW pv AS SELECT {s:String} AS s")
	execOK(t, src, "CREATE VIEW v AS SELECT s FROM pv(s = 'x')")
	if show := chtest.Strings(t, src, "SHOW CREATE TABLE v"); len(show) != 1 || !strings.Contains(show[0], "[HIDDEN]") {
		t.Skip("this release shows the argument of the call")
	}
	eng := testEngine(t, env, src, fstest.MapFS{"m/module.yaml": file("")},
		engine.WithVars(engine.Vars{"CH_DB": dbName(t, src)}), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	var re *engine.DumpRefusedError
	if _, err := eng.Dump(t.Context(), "m"); !errors.As(err, &re) || !strings.Contains(re.Reason, "'[HIDDEN]': v;") {
		t.Fatalf("want a DumpRefusedError of v, got %v", err)
	}
}

// TestURLQueryCompared: two URL tables that differ only in the query of the URL read
// different data: Diff reports them different, and the schema.lock of one fails on the
// other (the query is compared, not hidden).
func TestURLQueryCompared(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough")
	}
	ctx := t.Context()
	a, b := chtest.Database(t, env), chtest.Database(t, env)
	execOK(t, a, "CREATE TABLE u (id UInt64) ENGINE = URL('http://localhost:1/x?dataset=orders', CSV)")
	execOK(t, b, "CREATE TABLE u (id UInt64) ENGINE = URL('http://localhost:1/x?dataset=customers', CSV)")
	if rep, err := engine.Diff(ctx, a, b); err != nil || len(rep.Different) != 1 || rep.Different[0].Object != "u" {
		t.Errorf("Diff of two datasets: %+v %v", rep, err)
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, a, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	module := withDump(fsys, d)
	vars := engine.WithVars(engine.Vars{"m.u.engine.0": "http://localhost:1/x?dataset=orders"})
	if err := testEngine(t, env, a, module, vars).CheckSchemaLock(ctx); err != nil {
		t.Errorf("the lock on its own database: %v", err)
	}
	if err := testEngine(t, env, b, module, vars).CheckSchemaLock(ctx); err == nil {
		t.Errorf("the lock of dataset=orders accepts dataset=customers")
	}
}

// TestLockErrorHidesValues: an error of the server about a schema.lock entry (a text it
// cannot format) shows the placeholder, not the value of the variable it expanded.
func TestLockErrorHidesValues(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough")
	}
	ctx := t.Context()
	db := chtest.Database(t, env)
	execOK(t, db, "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id")
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, db, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	lo := d.Lock.Objects["t"]
	lo.DDL = "CREATE TABLE t (`id` UInt64) ENGINE = MergeTree ORDER BY id SETTINGS s = '${PW}' '${PW}'"
	d.Lock.Objects["t"] = lo
	secret := "s3cr3t" + strconv.FormatInt(time.Now().UnixNano(), 36)
	err = testEngine(t, env, db, withDump(fsys, d), engine.WithVars(engine.Vars{"PW": secret})).CheckSchemaLock(ctx)
	if err == nil {
		t.Fatal("want an error of the server")
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("the error shows the value: %v", err)
	}
}
