//go:build integration

package engine_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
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
	// The author writes the file: a value of any type is compared as hidden.
	execOK(t, src, "CREATE VIEW pn AS SELECT {n:UInt64} AS n")
	execOK(t, src, "CREATE VIEW w AS SELECT n FROM pn(n = 10)")
	d, err := testEngine(t, env, src, fstest.MapFS{
		"m/module.yaml": file(""), "m/schema/v.sql": file("CREATE VIEW v (`s` String) AS SELECT s FROM pv(s = 'x')"),
		"m/schema/w.sql": file("CREATE VIEW w (`n` UInt64) AS SELECT n FROM pn(n = 10)"),
	}, engine.WithVars(engine.Vars{"CH_DB": dbName(t, src)})).Dump(t.Context(), "m")
	if err != nil {
		t.Fatal(explain(err))
	}
	if f := dumpedFile(d, "w.sql"); !f.Verbatim || strings.Contains(d.Lock.Objects["w"].DDL, "10") {
		t.Errorf("the view of the author: %s\n%s", f.Content, d.Lock.Objects["w"].DDL)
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

// TestPortableTargets (docs/spec/CLI.md, "Portable dump"): one dump of A installed into
// B by schema install and into C by schema render and a client is the same schema in
// both, and resolves in its own database: the view and the dictionary read the rows of
// B, the materialized view writes to the table of B, the refreshable view reads and
// writes there, and no DDL of B names A but where it is meant: a source of another
// server called like A (a variable) and data equal to the name of A (to check by hand). Kafka
// gets the broker, topic and group of the target.
func TestPortableTargets(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	a := chtest.Database(t, env)
	nameA := dbName(t, a)
	for _, s := range []string{
		"CREATE TABLE orders @on (id UInt64, amount UInt64) ENGINE = @replicated(orders) ORDER BY id",
		"CREATE TABLE paid @on (id UInt64, amount UInt64) ENGINE = @replicated(paid) ORDER BY id",
		"CREATE TABLE totals @on (n UInt64) ENGINE = @replicated(totals) ORDER BY n",
		"CREATE MATERIALIZED VIEW paid_mv @on TO paid AS SELECT id, amount FROM orders",
		// APPEND: the server refuses an RMV that replaces the rows of a replicated table
		// in a database that is not Replicated (each refresh would replace them on its
		// replica only). Without ON CLUSTER: the built-in placement of kind rmv on a
		// cluster, one copy; the test needs no other.
		"CREATE MATERIALIZED VIEW totals_rmv REFRESH EVERY 1 HOUR APPEND TO totals AS SELECT count() AS n FROM orders",
		"CREATE DICTIONARY amounts @on (id UInt64, amount UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' DB '" + nameA + "' TABLE 'orders')) LIFETIME(0) LAYOUT(FLAT())",
		// a source with a HOST, under the name of A: not proved to be this database (the
		// host resolves: a server that loads dictionaries at CREATE resolves it then)
		"CREATE DICTIONARY far @on (id UInt64, amount UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST '127.0.0.1' " +
			"PORT 9000 USER 'default' PASSWORD 'modhouse' DB '" + nameA + "' TABLE 'orders')) LIFETIME(0) LAYOUT(FLAT())",
		"CREATE VIEW labeled @on AS SELECT id, '" + nameA + "' AS label, '" + nameA + ".orders' AS src, " +
			"dictGet('" + nameA + ".amounts', 'amount', id) AS amount FROM orders",
		"CREATE TABLE queue @on (s String) ENGINE = Kafka('kafka-a:9092', 'a_orders', 'a_group', 'JSONEachRow')",
		// a column database of the data, which a value equal to the name of A is not
		"CREATE TABLE accounts @on (id UInt64, database String) ENGINE = @replicated(accounts) ORDER BY id",
		"CREATE DICTIONARY owners @on (id UInt64, database String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' QUERY 'SELECT id, database FROM " + nameA + ".accounts WHERE database = \\'" + nameA +
			"\\'')) LIFETIME(0) LAYOUT(FLAT())",
	} {
		execOK(t, a, env.SQL(s))
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, a, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if u := d.Portable.Unclassified; len(u) != 2 || u[0].Object != "labeled" || !strings.Contains(u[0].Reason, nameA) ||
		u[1].Object != "owners" || !strings.Contains(u[1].Reason, nameA) {
		t.Errorf("to check by hand: %+v", u)
	}
	module := withDump(fsys, d)
	// Dumped again over its own files, the dump is the same: every place is found again,
	// the unquoted port of far too.
	again, err := testEngine(t, env, a, module).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range again.Files {
		if !bytes.Equal(f.Content, d.Files[i].Content) {
			t.Errorf("%s dumped again:\n%s\nwas\n%s", f.Path, f.Content, d.Files[i].Content)
		}
	}
	if !bytes.Equal(again.Lock.Marshal(), d.Lock.Marshal()) {
		t.Errorf("the lock dumped again:\n%s\nwas\n%s", again.Lock.Marshal(), d.Lock.Marshal())
	}
	for _, f := range d.Files {
		if strings.Contains(string(f.Content), "'modhouse'") {
			t.Errorf("%s holds the password", f.Path)
		}
	}
	varsOf := func(db *sql.DB) engine.Option {
		vars := engine.Vars{"CH_DB": dbName(t, db), "CH_PASSWORD": "modhouse"}
		for _, v := range d.Portable.Variables {
			vars[v.Name] = v.Value
		}
		vars["m.amounts.source.password"], vars["m.far.source.password"] = "modhouse", "modhouse"
		vars["m.owners.source.password"] = "modhouse"
		vars["m.queue.engine.0"], vars["m.queue.engine.1"], vars["m.queue.engine.2"] = "kafka-b:9092", "b_orders", "b_group"

		return engine.WithVars(vars)
	}
	b, c := chtest.Database(t, env), chtest.Database(t, env)
	if _, err := testEngine(t, env, b, module, varsOf(b)).InstallSchema(ctx); err != nil {
		t.Fatalf("schema install: %v", explain(err))
	}
	rendered, err := testEngine(t, env, c, module, varsOf(c)).Render(ctx)
	if err != nil {
		t.Fatalf("schema render: %v", explain(err))
	}
	if err := runRendered(t, env, rendered.SQL); err != nil {
		t.Fatal(err)
	}
	diffOK(t, b, c)

	for _, q := range []string{
		"INSERT INTO orders VALUES (2, 20)", "INSERT INTO accounts VALUES (1, '" + nameA + "'), (2, 'other')",
		"SYSTEM RELOAD DICTIONARY amounts", "SYSTEM RELOAD DICTIONARY owners", "SYSTEM REFRESH VIEW totals_rmv",
		"SYSTEM WAIT VIEW totals_rmv",
	} {
		execOK(t, b, q)
	}
	execOK(t, a, "INSERT INTO orders VALUES (1, 10)")
	want(t, "the view of B", chtest.Strings(t, b,
		"SELECT concat(toString(id), ' ', label, ' ', src, ' ', toString(amount)) FROM labeled"),
		[]string{"2 " + nameA + " " + nameA + ".orders 20"})
	want(t, "the materialized view of B", chtest.Strings(t, b, "SELECT toString(id) FROM paid"), []string{"2"})
	want(t, "the refreshable view of B", chtest.Strings(t, b, "SELECT toString(max(n)) FROM totals"), []string{"1"})
	// The dictionary of B reads the accounts of B, the value of the data kept.
	want(t, "the dictionary of B", chtest.Strings(t, b,
		"SELECT concat(toString(dictHas('owners', toUInt64(1))), toString(dictHas('owners', toUInt64(2))))"),
		[]string{"10"})
	want(t, "the materialized view of A", chtest.Strings(t, a, "SELECT toString(id) FROM paid"), []string{"1"})
	for _, row := range chtest.Strings(t, b, "SELECT concat(name, ': ', create_table_query) FROM system.tables "+
		"WHERE database = currentDatabase() AND name NOT IN ('far', 'labeled', 'owners')") {
		if strings.Contains(row, nameA) {
			t.Errorf("an object of B names A: %s", row)
		}
	}
	// The port of a source is a variable that keeps its type: a number.
	if far := chtest.Strings(t, b, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() "+
		"AND name = 'far'"); len(far) != 1 || !strings.Contains(far[0], "PORT 9000 ") {
		t.Errorf("the source of far in B: %q", far)
	}
	queue := chtest.Strings(t, b, "SELECT engine_full FROM system.tables WHERE database = currentDatabase() AND "+
		"name = 'queue'")
	if len(queue) != 1 || !strings.Contains(queue[0], "'kafka-b:9092', 'b_orders', 'b_group'") {
		t.Errorf("the Kafka table of B: %q", queue)
	}
}

// TestSecretPlaces (docs/spec/CLI.md, "Portable dump"): a known credential is a required
// variable whether the server hides it or shows it:
// its value is in no file, lock entry or report, and a name the author gave it is kept
// by the next dump.
func TestSecretPlaces(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the classification does not depend on the topology")
	}
	ctx := t.Context()
	secret := "s3cr3t" + strconv.FormatInt(time.Now().UnixNano(), 36)
	db := chtest.Database(t, env)
	execOK(t, db, "CREATE TABLE s (id UInt64) ENGINE = MySQL('localhost:1', 'db', 't', 'u', '"+secret+"')")
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, db, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	report, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	text.Write(report)
	text.Write(d.Lock.Marshal())
	for _, f := range d.Files {
		text.Write(f.Content)
	}
	if strings.Contains(text.String(), secret) {
		t.Fatalf("the dump shows the secret:\n%s", text.String())
	}
	if !slices.ContainsFunc(d.Portable.Variables, func(v engine.Variable) bool {
		return v.Name == "m.s.engine.4" && v.Required && v.Value == ""
	}) {
		t.Errorf("variables %+v", d.Portable.Variables)
	}
	// The author names it; the next dump keeps the name and still shows no value.
	renamed := withDump(fsys, d)
	renamed["m/schema/s.sql"] = file(strings.ReplaceAll(string(renamed["m/schema/s.sql"].Data),
		"${m.s.engine.4}", "${MYSQL_PASSWORD}"))
	again, err := testEngine(t, env, db, renamed).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if c := string(again.Files[0].Content); !strings.Contains(c, "'${MYSQL_PASSWORD}'") || strings.Contains(c, secret) {
		t.Errorf("the dump again:\n%s", c)
	}
	if report, err := json.Marshal(again); err != nil || strings.Contains(string(report), secret) {
		t.Errorf("the report of the dump again shows the secret: %s", report)
	}
}

// TestPortableAliasQueries checks the results, not just rewritten text: a
// dictionary query may use the source database name as an alias or as data.
func TestPortableAliasQueries(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough for the query semantics")
	}
	ctx := t.Context()
	src, dst := chtest.Database(t, env), chtest.Database(t, env)
	db := dbName(t, src)
	for _, q := range []string{
		"CREATE TABLE orders (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE accounts (id UInt64, orders UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE DICTIONARY alias_orders (id UInt64, value UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' QUERY 'SELECT id, " + db + ".orders AS value FROM " + db + ".accounts AS " + db +
			"')) LIFETIME(0) LAYOUT(FLAT())",
		// the same alias written without AS
		"CREATE DICTIONARY implicit_orders (id UInt64, value UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' QUERY 'SELECT id, " + db + ".orders AS value FROM " + db + ".accounts " + db +
			"')) LIFETIME(0) LAYOUT(FLAT())",
		"CREATE DICTIONARY alias_database (id UInt64, database String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' QUERY 'SELECT toUInt64(dummy) + 1 AS id, \\'" + db + "\\' AS database FROM system.one " +
			"WHERE database = \\'" + db + "\\'')) LIFETIME(0) LAYOUT(FLAT())",
	} {
		execOK(t, src, q)
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	d, err := testEngine(t, env, src, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Portable.Unclassified) != 3 {
		t.Fatalf("want three queries to check by hand: %+v", d.Portable.Unclassified)
	}
	vars := engine.Vars{
		"CH_DB": dbName(t, dst), "m.alias_orders.source.user": "default", "m.alias_orders.source.password": "modhouse",
		"m.alias_database.source.user": "default", "m.alias_database.source.password": "modhouse",
		"m.implicit_orders.source.user": "default", "m.implicit_orders.source.password": "modhouse",
	}
	if _, err := testEngine(t, env, dst, withDump(fsys, d), engine.WithVars(vars)).InstallSchema(ctx); err != nil {
		t.Fatal(err)
	}
	execOK(t, src, "INSERT INTO accounts VALUES (1, 10)")
	execOK(t, dst, "INSERT INTO accounts VALUES (1, 20)")
	for _, conn := range []*sql.DB{src, dst} {
		execOK(t, conn, "SYSTEM RELOAD DICTIONARY alias_orders")
		execOK(t, conn, "SYSTEM RELOAD DICTIONARY implicit_orders")
		execOK(t, conn, "SYSTEM RELOAD DICTIONARY alias_database")
		want(t, "the database alias", chtest.Strings(t, conn,
			"SELECT dictGet('alias_database', 'database', toUInt64(1))"), []string{db})
	}
	want(t, "source orders", chtest.Strings(t, src,
		"SELECT toString(dictGet('alias_orders', 'value', toUInt64(1)))"), []string{"10"})
	want(t, "target orders", chtest.Strings(t, dst,
		"SELECT toString(dictGet('alias_orders', 'value', toUInt64(1)))"), []string{"20"})
	want(t, "source orders without AS", chtest.Strings(t, src,
		"SELECT toString(dictGet('implicit_orders', 'value', toUInt64(1)))"), []string{"10"})
	want(t, "target orders without AS", chtest.Strings(t, dst,
		"SELECT toString(dictGet('implicit_orders', 'value', toUInt64(1)))"), []string{"20"})
	diffOK(t, src, dst)
}
