package ddl

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
)

// SHOW CREATE output of ClickHouse 25.3 for database "probe".
const (
	showTable = "CREATE TABLE probe.t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
		"ENGINE = ReplicatedReplacingMergeTree('/clickhouse/{cluster}/{shard}/probe/t1-{uuid}', '{replica}', v)\n" +
		"ORDER BY id\nSETTINGS index_granularity = 8192"
	showKafka = "CREATE TABLE probe.k\n(\n    `id` UInt64\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'pfx_topic', kafka_group_name = 'grp', " +
		"kafka_format = 'JSONEachRow', kafka_num_consumers = 1"
	showMV  = "CREATE MATERIALIZED VIEW probe.mv TO probe.t2\n(\n    `id` UInt64,\n    `v` UInt8\n)\nAS SELECT\n    id,\n    1 AS v\nFROM probe.k"
	showRMV = "CREATE MATERIALIZED VIEW probe.rmv\nREFRESH EVERY 1 HOUR APPEND TO probe.t1\n(\n    `id` UInt64,\n" +
		"    `v` UInt32\n)\nDEFINER = default SQL SECURITY DEFINER\nAS SELECT\n    id,\n    v\nFROM probe.t2"
	showView = "CREATE VIEW probe.v\n(\n    `id` UInt64\n)\nAS SELECT id\nFROM probe.t1\nWHERE id > 1"
	showDict = "CREATE DICTIONARY probe.d\n(\n    `id` UInt64,\n    `v` UInt32\n)\nPRIMARY KEY id\n" +
		"SOURCE(CLICKHOUSE(TABLE 't1' DB 'probe' USER 'default' PASSWORD '[HIDDEN]' QUERY 'SELECT id, v FROM probe.t1'))\n" +
		"LIFETIME(MIN 0 MAX 300)\nLAYOUT(HASHED())"
)

func TestNormalise(t *testing.T) {
	objects := map[string]bool{"t1": true, "t2": true, "k": true, "mv": true, "rmv": true, "v": true, "d": true}
	cases := []struct{ in, db, want string }{
		{showTable, "probe", "CREATE TABLE t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
			"ENGINE = ReplicatedReplacingMergeTree('<path>', '<replica>', v)\nORDER BY id\nSETTINGS index_granularity = 8192"},
		{showRMV, "probe", "CREATE MATERIALIZED VIEW rmv\nREFRESH EVERY 1 HOUR APPEND TO t1\n(\n    `id` UInt64,\n" +
			"    `v` UInt32\n)\nAS SELECT\n    id,\n    v\nFROM t2"},
		{showDict, "probe", "CREATE DICTIONARY d\n(\n    `id` UInt64,\n    `v` UInt32\n)\nPRIMARY KEY id\n" +
			"SOURCE(CLICKHOUSE(TABLE 't1' DB '<db>' USER 'default' PASSWORD '[HIDDEN]' QUERY 'SELECT id, v FROM t1'))\n" +
			"LIFETIME(MIN 0 MAX 300)\nLAYOUT(HASHED())"},
		// Quoted names; other databases (default included) are kept.
		{
			"CREATE VIEW `my-db`.v AS SELECT 1 FROM `my-db`.`t1` JOIN default.k USING id JOIN probe.t2", "my-db",
			"CREATE VIEW v AS SELECT 1 FROM `t1` JOIN default.k USING id JOIN probe.t2",
		},
		// The SQL of a dictionary query: comments dropped, whitespace collapsed, literals kept.
		{
			"SOURCE(CLICKHOUSE(QUERY '  SELECT id -- c\\n FROM x.t1\\n WHERE s = \\'a  b\\'' INVALIDATE_QUERY ' SELECT 2 '))", "x",
			"SOURCE(CLICKHOUSE(QUERY 'SELECT id FROM t1 WHERE s = \\'a  b\\'' INVALIDATE_QUERY 'SELECT 2'))",
		},
		// The database name as a literal inside a dictionary query.
		{
			"SOURCE(CLICKHOUSE(INVALIDATE_QUERY 'SELECT max(modification_time) FROM system.parts " +
				"WHERE database = \\'x\\' AND table = \\'t\\''))", "x",
			"SOURCE(CLICKHOUSE(INVALIDATE_QUERY 'SELECT max(modification_time) FROM system.parts " +
				"WHERE database = \\'<db>\\' AND table = \\'t\\''))",
		},
		{"CREATE TABLE xprobe.t1 (a String) ENGINE = Memory", "probe", "CREATE TABLE xprobe.t1 (a String) ENGINE = Memory"},
		// A database named like a column: only names of objects lose the qualification.
		{
			"CREATE VIEW events.v\n(\n    `events.name` Array(String)\n)\nAS SELECT\n    events.name,\n" +
				"    dictGet('events.d', 'v', id) AS n,\n    'events.name' AS s\nFROM events.t1",
			"events",
			"CREATE VIEW v\n(\n    `events.name` Array(String)\n)\nAS SELECT\n    events.name,\n" +
				"    dictGet('d', 'v', id) AS n,\n    'events.name' AS s\nFROM t1",
		},
		// Parameterised-view calls as 25.5 (db.v(…)) and 25.8+ (`db.v`(…)) print them; a
		// quoted name of another database, or not called, stays.
		{
			"SELECT * FROM x.v(p = 1), `x.v`(p = 2), `y.v`(p = 3), `x.v` AS c", "x",
			"SELECT * FROM v(p = 1), v(p = 2), `y.v`(p = 3), `x.v` AS c",
		},
		// The database argument of Distributed, Buffer, Merge; other databases stay.
		{
			"ENGINE = Distributed('default', 'x', 't1', rand())\nENGINE = Distributed('default', 'y', 't1')\n" +
				"ENGINE = Buffer('x', 't1', 1, 10, 100, 10000, 1000000, 10000000, 100000000)\nENGINE = Merge('x', '^t')", "x",
			"ENGINE = Distributed('default', '<db>', 't1', rand())\nENGINE = Distributed('default', 'y', 't1')\n" +
				"ENGINE = Buffer('<db>', 't1', 1, 10, 100, 10000, 1000000, 10000000, 100000000)\nENGINE = Merge('<db>', '^t')",
		},
		// Engine arguments that are not path and replica stay.
		{"ENGINE = ReplicatedMergeTree", "x", "ENGINE = ReplicatedMergeTree"},
		{
			"ENGINE = ReplicatedVersionedCollapsingMergeTree(sign, ver)", "x",
			"ENGINE = ReplicatedVersionedCollapsingMergeTree(sign, ver)",
		},
	}
	for _, c := range cases {
		got := Normalise(c.in, c.db, objects)
		if got != c.want {
			t.Errorf("Normalise(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
		if again := Normalise(got, c.db, objects); again != got {
			t.Errorf("not idempotent:\n%q\n%q", got, again)
		}
	}
	if got := RemoveDefiner(showRMV); got != strings.Replace(showRMV, "\nDEFINER = default SQL SECURITY DEFINER", "", 1) {
		t.Errorf("RemoveDefiner: %q", got)
	}
}

func TestLineDiff(t *testing.T) {
	a := "CREATE TABLE t\n(\n    `a` UInt8,\n    `b` String\n)\nENGINE = MergeTree\nORDER BY a\nSETTINGS x = 1"
	b := "CREATE TABLE t\n(\n    `a` UInt16,\n    `b` String\n)\nENGINE = MergeTree\nORDER BY a\nSETTINGS x = 1"
	want := "  CREATE TABLE t\n  (\n-     `a` UInt8,\n+     `a` UInt16,\n      `b` String\n  )\n  …"
	if got := LineDiff(a, b); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if LineDiff(a, a) != "" {
		t.Fatal("equal input")
	}
}

func TestKindOf(t *testing.T) {
	for _, tc := range []struct{ engine, create, want string }{
		{"Dictionary", "CREATE DICTIONARY probe.d (`k` UInt64) PRIMARY KEY k SOURCE(NULL()) LAYOUT(FLAT()) LIFETIME(0)", project.KindDict},
		{"Dictionary", "CREATE TABLE probe.td (`k` UInt64) ENGINE = Dictionary(probe.d)", project.KindTable},
		{"Kafka", "CREATE TABLE probe.k (`id` UInt64) ENGINE = Kafka SETTINGS kafka_format = 'JSONEachRow'", project.KindTable},
		{"MaterializedView", showMV, project.KindMV},
		{"MaterializedView", showRMV, project.KindRMV},
		{"View", "CREATE VIEW probe.v (`id` UInt64) AS SELECT id FROM probe.t", project.KindView},
		{"LiveView", "CREATE LIVE VIEW probe.lv AS SELECT 1", project.KindOther},
		{"WindowView", "CREATE WINDOW VIEW probe.wv AS SELECT 1", project.KindOther},
	} {
		if got := KindOf(tc.engine, tc.create); got != tc.want {
			t.Errorf("%s %q: got %s, want %s", tc.engine, tc.create, got, tc.want)
		}
	}
}

func TestTransform(t *testing.T) {
	broker, err := CompileRule(`kafka_broker_list = '[^']*'`, `kafka_broker_list = '${KAFKA_BROKER_LIST}'`)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := CompileRule(`kafka_topic_list = '[a-z]+_([^']*)'`, `kafka_topic_list = '${TOPIC_PREFIX}$1'`)
	if err != nil {
		t.Fatal(err)
	}
	pw, err := CompileRule(`PASSWORD '\[HIDDEN\]'`, `PASSWORD '${CH_PASSWORD}'`)
	if err != nil {
		t.Fatal(err)
	}
	cluster := TransformOptions{DB: "probe", OnCluster: "{cluster}", Rules: []Rule{broker, topic, pw}}
	cases := []struct {
		name string
		in   string
		o    TransformOptions
		want string
	}{
		{"replicated table", showTable, cluster, "CREATE TABLE IF NOT EXISTS t1 ON CLUSTER '{cluster}'\n(\n    `id` UInt64,\n" +
			"    `v` UInt32\n)\nENGINE = ReplicatedReplacingMergeTree('/clickhouse/{cluster}/{shard}/{database}/t1-{uuid}', " +
			"'{replica}', v)\nORDER BY id\nSETTINGS index_granularity = 8192;\n"},
		{
			"template", showTable,
			TransformOptions{DB: "probe", ReplicatedArgs: "'/t/{table}', '{replica}'"},
			"CREATE TABLE IF NOT EXISTS t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"ENGINE = ReplicatedReplacingMergeTree('/t/{table}', '{replica}', v)\nORDER BY id\nSETTINGS index_granularity = 8192;\n",
		},
		{"kafka", showKafka, cluster, "CREATE TABLE IF NOT EXISTS k ON CLUSTER '{cluster}'\n(\n    `id` UInt64\n)\nENGINE = Kafka\n" +
			"SETTINGS kafka_broker_list = '${KAFKA_BROKER_LIST}', kafka_topic_list = '${TOPIC_PREFIX}topic', " +
			"kafka_group_name = 'grp', kafka_format = 'JSONEachRow', kafka_num_consumers = 1;\n"},
		{
			"rmv without cluster", showRMV,
			TransformOptions{DB: "probe"},
			"CREATE MATERIALIZED VIEW IF NOT EXISTS rmv\nREFRESH EVERY 1 HOUR APPEND TO t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"AS SELECT\n    id,\n    v\nFROM t2;\n",
		},
		{"mv", showMV, cluster, "CREATE MATERIALIZED VIEW IF NOT EXISTS mv ON CLUSTER '{cluster}' TO t2\n(\n    `id` UInt64,\n" +
			"    `v` UInt8\n)\nAS SELECT\n    id,\n    1 AS v\nFROM k;\n"},
		{"view", showView + " AND x = '${y}'", cluster, "CREATE OR REPLACE VIEW v ON CLUSTER '{cluster}'\n(\n    `id` UInt64\n)\n" +
			"AS SELECT id\nFROM t1\nWHERE id > 1 AND x = '$${y}';\n"},
		{"dict", showDict, cluster, "CREATE DICTIONARY IF NOT EXISTS d ON CLUSTER '{cluster}'\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
			"PRIMARY KEY id\nSOURCE(CLICKHOUSE(TABLE 't1' DB 'probe' USER 'default' PASSWORD '${CH_PASSWORD}' " +
			"QUERY 'SELECT id, v FROM probe.t1'))\nLIFETIME(MIN 0 MAX 300)\nLAYOUT(HASHED());\n"},
		{
			"dict with database var", "CREATE DICTIONARY probe.d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'probe' " +
				"QUERY '\\n  SELECT id FROM `probe`.t1 JOIN probe.t2 USING id WHERE s = \\'a\\\\nb\\' AND d = \\'probe\\'\\n'))",
			TransformOptions{DB: "probe", DatabaseVar: "CH_DB"},
			"CREATE DICTIONARY IF NOT EXISTS d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB '${CH_DB}' " +
				"QUERY '\n  SELECT id FROM `${CH_DB}`.t1 JOIN ${CH_DB}.t2 USING id WHERE s = \\'a\\\\nb\\' AND d = \\'${CH_DB}\\'\n'));\n",
		},
		{
			"parameterised view calls keep the database", "CREATE MATERIALIZED VIEW probe.r\nREFRESH EVERY 1 HOUR TO probe.t\n" +
				"(\n    `k` UInt64\n)\nAS SELECT k\nFROM probe.pv(n = 1) AS a, `probe`.`pv`(n = 2) AS b, `probe.pv`(n = 3) AS c, probe.t",
			TransformOptions{DB: "probe", Name: "r", DatabaseVar: "CH_DB"},
			"CREATE MATERIALIZED VIEW IF NOT EXISTS r\nREFRESH EVERY 1 HOUR TO t\n(\n    `k` UInt64\n)\nAS SELECT k\n" +
				"FROM ${CH_DB}.pv(n = 1) AS a, ${CH_DB}.`pv`(n = 2) AS b, `${CH_DB}.pv`(n = 3) AS c, t;\n",
		},
		{
			// A literal equal to the database is the database only where a database goes.
			"literals named like the database", "CREATE TABLE probe.b AS probe.t ENGINE = Buffer('probe', 't', 1, 1, 1, 1, 1, 1, 1)\n" +
				"SETTINGS kafka_topic_list = 'probe', x = dictGet('probe.d', 'probe', 1)",
			TransformOptions{DB: "probe", Name: "b", DatabaseVar: "CH_DB"},
			"CREATE TABLE IF NOT EXISTS b AS t ENGINE = Buffer('${CH_DB}', 't', 1, 1, 1, 1, 1, 1, 1)\n" +
				"SETTINGS kafka_topic_list = 'probe', x = dictGet('${CH_DB}.d', 'probe', 1);\n",
		},
		{
			"call without database var", "CREATE VIEW probe.v AS SELECT k FROM probe.pv(n = 1), probe.t",
			TransformOptions{DB: "probe", Name: "v"},
			"CREATE OR REPLACE VIEW v AS SELECT k FROM probe.pv(n = 1), t;\n",
		},
		{
			"unknown kind", "CREATE LIVE VIEW probe.lv\n(\n    `n` UInt64\n)\nAS SELECT count() AS n\nFROM probe.t1",
			TransformOptions{DB: "probe", Name: "lv", OnCluster: "{cluster}"},
			"CREATE LIVE VIEW IF NOT EXISTS lv ON CLUSTER '{cluster}'\n(\n    `n` UInt64\n)\nAS SELECT count() AS n\nFROM t1;\n",
		},
		{
			"quoted name", "CREATE VIEW probe.`my view` AS SELECT 1",
			TransformOptions{DB: "probe", Name: "my view", OnCluster: "c"},
			"CREATE OR REPLACE VIEW `my view` ON CLUSTER 'c' AS SELECT 1;\n",
		},
	}
	for _, c := range cases {
		got, err := Transform(c.in, c.o)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}

	// A hidden password stays: Bindings or the author restore it (Restores).
	if got, err := Transform(showDict, TransformOptions{DB: "probe"}); err != nil || !strings.Contains(got, "'[HIDDEN]'") {
		t.Fatalf("hidden password: %q %v", got, err)
	}
}

// TestLockDDL: sentinels and the project rules become placeholders; a literal ${ is
// escaped.
func TestLockDDL(t *testing.T) {
	broker, err := CompileRule(`kafka_broker_list = '[^']*'`, `kafka_broker_list = '${KAFKA_BROKER_LIST}'`)
	if err != nil {
		t.Fatal(err)
	}
	in := "CREATE TABLE k\n(\n    `id` UInt64 DEFAULT '${x}'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = '__modhouse_TOPIC_PREFIX_end__limits'"
	want := "CREATE TABLE k\n(\n    `id` UInt64 DEFAULT '$${x}'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = '${KAFKA_BROKER_LIST}', kafka_topic_list = '${TOPIC_PREFIX}limits'"
	if got := LockDDL(in, []Rule{broker}); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// TestBindings: a setting bound to a variable in the sources gets the placeholder back
// when the value matches; the single PASSWORD literal of the sources replaces
// '[HIDDEN]'; what is left is listed by Restores.
func TestBindings(t *testing.T) {
	b := SourceBindings(
		"CREATE TABLE k (a String) ENGINE = Kafka SETTINGS kafka_topic_list = 'x = ${N}', "+
			"kafka_num_consumers = ${N} -- kafka_max_block_size = ${M}\n",
		"ALTER TABLE k MODIFY SETTING kafka_poll_max_batch_size = ${A}, kafka_skip_broken_messages = ${A}",
		"CREATE TABLE k2 (a String) ENGINE = Kafka SETTINGS kafka_poll_max_batch_size = ${B}",
		"CREATE DICTIONARY d (k UInt64) PRIMARY KEY k SOURCE(CLICKHOUSE(USER 'u' PASSWORD '${PW}'))",
	)
	want := map[string]string{"kafka_num_consumers": "N", "kafka_poll_max_batch_size": "", "kafka_skip_broken_messages": "A"}
	if !reflect.DeepEqual(b.Settings, want) || b.Password != "'${PW}'" {
		t.Fatalf("bindings %v %q", b.Settings, b.Password)
	}
	lookup := envsub.MapLookup(map[string]string{"N": "1", "A": "7"})
	in := "CREATE TABLE k (`a` String) ENGINE = Kafka SETTINGS kafka_topic_list = 'kafka_num_consumers = 1', " +
		"kafka_num_consumers = 1, kafka_skip_broken_messages = 8;\n" +
		"CREATE DICTIONARY d (`k` UInt64) PRIMARY KEY k\nSOURCE(CLICKHOUSE(USER 'u' PASSWORD '[HIDDEN]'));\n"
	got := b.Apply(in, lookup)
	wantDDL := "CREATE TABLE k (`a` String) ENGINE = Kafka SETTINGS kafka_topic_list = 'kafka_num_consumers = 1', " +
		"kafka_num_consumers = ${N}, kafka_skip_broken_messages = 8;\n" +
		"CREATE DICTIONARY d (`k` UInt64) PRIMARY KEY k\nSOURCE(CLICKHOUSE(USER 'u' PASSWORD '${PW}'));\n"
	if got != wantDDL {
		t.Fatalf("Apply:\n got %s\nwant %s", got, wantDDL)
	}
	project := SourceBindings("CREATE TABLE x (a String) ENGINE = Kafka SETTINGS kafka_num_consumers = ${N}")
	rs := Restores(in, project, lookup)
	if len(rs) != 2 || rs[0].Line != 1 || rs[1].Line != 3 || !strings.HasPrefix(rs[1].Text, "SOURCE(") {
		t.Fatalf("Restores %+v", rs)
	}
	if rs := Restores(got, project, lookup); len(rs) != 0 {
		t.Fatalf("Restores after Apply %+v", rs)
	}
}

// TestBindingsEmpty: EMPTY of a refreshable view comes back from its source.
func TestBindingsEmpty(t *testing.T) {
	b := SourceBindings("CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR APPEND TO t EMPTY AS SELECT 1 AS n")
	in := "CREATE MATERIALIZED VIEW IF NOT EXISTS r\nREFRESH EVERY 1 HOUR APPEND TO t\n(\n    `n` UInt8\n)\nAS SELECT 1 AS n;\n"
	want := "CREATE MATERIALIZED VIEW IF NOT EXISTS r\nREFRESH EVERY 1 HOUR APPEND TO t\n(\n    `n` UInt8\n)\nEMPTY AS SELECT 1 AS n;\n"
	if got := b.Apply(in, envsub.MapLookup(nil)); got != want {
		t.Fatalf("got %q", got)
	}
	if got := b.Apply(want, envsub.MapLookup(nil)); got != want {
		t.Fatalf("twice: %q", got)
	}
	if got := SourceBindings("CREATE TABLE e (a UInt8) ENGINE = Memory").Apply(in, envsub.MapLookup(nil)); got != in {
		t.Fatalf("without EMPTY in the source: %q", got)
	}
}

func TestUnSentinel(t *testing.T) {
	in := "'" + Sentinel("TOPIC_PREFIX") + "x', '" + Sentinel("A_") + "__" + Sentinel("B") + "', '__modhouse_lower_end__'"
	if got, want := UnSentinel(in), "'${TOPIC_PREFIX}x', '${A_}__${B}', '__modhouse_lower_end__'"; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestSplitArgs(t *testing.T) {
	args, n := splitArgs("'a,b', f(x, y), 'c)'), rest")
	if len(args) != 3 || args[1] != "f(x, y)" || args[2] != "'c)'" || n != len("'a,b', f(x, y), 'c)')") {
		t.Fatalf("%q %d", args, n)
	}
	if args, _ := splitArgs(")"); len(args) != 0 {
		t.Fatalf("%q", args)
	}
}

func TestGraphScan(t *testing.T) {
	g := &Graph{Database: "probe", Objects: map[string]*Object{}}
	for name, create := range map[string]string{
		"t1": showTable, "t2": "CREATE TABLE probe.t2 (id UInt64) ENGINE = Memory", "k": showKafka,
		"mv": showMV, "rmv": showRMV, "v": showView, "d": showDict,
		"x": "CREATE VIEW probe.x AS SELECT dictGet('probe.d', 'v', id), dictGet('gone', 'v', id) FROM t1 " +
			"JOIN other.t9 USING id JOIN numbers(3) USING id JOIN pv(a = 1) USING id",
		"pv": "CREATE VIEW probe.pv AS SELECT id FROM probe.t1 WHERE id = {a:UInt64}",
	} {
		g.Objects[name] = &Object{Name: name, Create: create}
	}
	g.Objects["mv"].FiresOn = []string{"k"}
	g.Objects["mv"].Engine, g.Objects["rmv"].Engine = engineMV, engineMV
	for _, o := range g.Objects {
		g.scan(o)
	}
	edges := func(es []Edge) string {
		out := make([]string, 0, len(es))
		for _, e := range es {
			out = append(out, string(e.Kind)+":"+e.To)
		}

		return strings.Join(out, " ")
	}
	for name, want := range map[string]string{
		"mv":  "to:t2 fires_on:k",
		"rmv": "to:t1 ref:t2",
		"d":   "source:t1",
		"x":   "dict:d ref:t1 ref:pv",
	} {
		if got := edges(g.Objects[name].Refs); got != want {
			t.Errorf("%s: refs %q, want %q", name, got, want)
		}
	}
	x := g.Objects["x"]
	if got := edges(x.External); got != "ref:other.t9" {
		t.Errorf("external %q", got)
	}
	if got := edges(x.Missing); got != "dict:gone" {
		t.Errorf("missing %q", got)
	}
	if !g.Objects["rmv"].IsRMV() || g.Objects["rmv"].IsMV() || !g.Objects["mv"].IsMV() {
		t.Error("IsMV / IsRMV")
	}
}

func TestGraphCheck(t *testing.T) {
	g := &Graph{Database: "p", Objects: map[string]*Object{
		"t":  {Name: "t", Create: "CREATE TABLE p.t (a UInt8) ENGINE = Memory"},
		"d":  {Name: "d", Create: "CREATE DICTIONARY p.d (a UInt8) PRIMARY KEY a SOURCE(CLICKHOUSE(TABLE 't'))"},
		"v":  {Name: "v", Create: "CREATE VIEW p.v AS SELECT dictGet(concat('d', ''), 'a', 1)", Loading: []string{"d"}},
		"mv": {Name: "mv", Create: "CREATE MATERIALIZED VIEW p.mv TO p.t AS SELECT 1 AS a", Target: "t2"},
		"dead": {
			Name: "dead", Engine: "MaterializedView",
			Create: "CREATE MATERIALIZED VIEW p.dead TO p.t AS WITH e AS (SELECT a FROM p.t) SELECT a FROM e",
		},
		"far": {
			Name: "far", Engine: "MaterializedView",
			Create: "CREATE MATERIALIZED VIEW p.far TO p.t AS SELECT a FROM q.src JOIN p.t USING a",
		},
		"gen": {Name: "gen", Engine: "MaterializedView", Create: "CREATE MATERIALIZED VIEW p.gen TO p.t AS SELECT 1 AS a"},
	}}
	g.Objects["mv"].FiresOn = []string{"t"}
	for _, o := range g.Objects {
		g.scan(o)
	}
	got := make([]string, 0, 4)
	for _, p := range g.Check(nil) {
		got = append(got, p.Object+": "+p.Text)
	}
	want := []string{
		"dead: reads t but fires on no table: no table lists it in system.tables.dependencies, so an insert does not fire it",
		"mv: the server records a dependency on t (system.tables.dependencies) that the scan of its DDL does not find",
		"mv: the server records a dependency on t2 (system.tables.target_table) that the scan of its DDL does not find",
		"v: dictGet() with a computed name",
		"v: the server records a dependency on d (system.tables.loading_dependencies) that the scan of its DDL does not find",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("problems\n got %q\nwant %q", got, want)
	}
	if n := len(g.Check(map[string]bool{"v": true, "dead": true})); n != 2 {
		t.Errorf("opaque v, dead: %d problems, want 2 (mv)", n)
	}
}

func TestClassesAndCycles(t *testing.T) {
	obj := func(name, engine, create string, firesOn ...string) *Object {
		return &Object{Name: name, Engine: engine, Create: create, FiresOn: firesOn}
	}
	g := &Graph{Database: "p", Objects: map[string]*Object{}}
	for _, o := range []*Object{
		obj("t", "MergeTree", "CREATE TABLE p.t (a UInt8) ENGINE = MergeTree"),
		obj("k", "Kafka", "CREATE TABLE p.k (a UInt8) ENGINE = Kafka"),
		obj("pg", "MaterializedPostgreSQL", "CREATE TABLE p.pg (a UInt8) ENGINE = MaterializedPostgreSQL"),
		obj("odd", "FutureEngine", "CREATE TABLE p.odd (a UInt8) ENGINE = FutureEngine"),
		obj("r", engineMV, "CREATE MATERIALIZED VIEW p.r REFRESH EVERY 1 HOUR ENGINE = Memory AS SELECT a FROM p.t"),
		obj("re", engineMV, "CREATE MATERIALIZED VIEW p.re REFRESH EVERY 1 HOUR ENGINE = Memory EMPTY AS SELECT a FROM p.t"),
		obj("m_t", engineMV, "CREATE MATERIALIZED VIEW p.m_t TO p.t AS SELECT a FROM p.t", "t"),
		obj("m_k", engineMV, "CREATE MATERIALIZED VIEW p.m_k TO p.t AS SELECT a FROM p.k", "k"),
		obj("m_pg", engineMV, "CREATE MATERIALIZED VIEW p.m_pg TO p.t AS SELECT a FROM p.pg", "pg"),
		obj("m_odd", engineMV, "CREATE MATERIALIZED VIEW p.m_odd TO p.t AS SELECT a FROM p.odd", "odd"),
		obj("m_r", engineMV, "CREATE MATERIALIZED VIEW p.m_r TO p.t AS SELECT a FROM p.r", "r"),
		obj("m_re", engineMV, "CREATE MATERIALIZED VIEW p.m_re TO p.t AS SELECT a FROM p.re", "re"),
		obj("v", engineView, "CREATE VIEW p.v AS SELECT a FROM p.t"),
		obj("d", "Dictionary", "CREATE DICTIONARY p.d (a UInt8) PRIMARY KEY a SOURCE(CLICKHOUSE(TABLE 't'))"),
	} {
		g.Objects[o.Name] = o
	}
	for _, o := range g.Objects {
		g.scan(o)
	}
	re := g.Objects["re"]
	re.Empty = true // from the schema file: the server does not keep EMPTY
	passive := func(e string) bool { return e == "MergeTree" || e == "Memory" || e == "Kafka" }
	cc := ClassConfig{Passive: passive, Streaming: func(e string) bool { return e == "Kafka" }}
	classes := g.Classes(cc)
	for name, want := range map[string]Class{
		"t": Passive, "k": Passive, "v": Passive, "d": Passive, "pg": Initiator, "odd": Initiator,
		"r": Initiator, "m_t": Trigger, "m_k": Initiator, "m_pg": Initiator, "m_odd": Initiator, "m_r": Initiator,
	} {
		if classes[name].Class != want {
			t.Errorf("%s: %s (%s), want %s", name, classes[name].Class, classes[name].Why, want)
		}
	}
	problems, warnings := g.Cycles(cc)
	render := func(ps []Problem) string {
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, p.Object)
		}

		return strings.Join(out, " ")
	}
	if got := render(problems); got != "m_pg m_r" {
		t.Errorf("problems %q, want m_pg m_r", got)
	}
	if got := render(warnings); got != "m_odd" {
		t.Errorf("warnings %q, want m_odd", got)
	}
	cc.Opaque = map[string]bool{"m_r": true}
	if c := g.Classes(cc)["m_r"]; c.Class != Initiator || !strings.Contains(c.Why, "opaque") {
		t.Errorf("opaque m_r: %+v", c)
	}
}

func TestUnsafeFlow(t *testing.T) {
	g := &Graph{Database: "p", Objects: map[string]*Object{}}
	for _, o := range []*Object{
		{Name: "t", Engine: "MergeTree", Create: "CREATE TABLE p.t (a UInt8) ENGINE = MergeTree"},
		{Name: "t2", Engine: "MergeTree", Create: "CREATE TABLE p.t2 (a UInt8) ENGINE = MergeTree"},
		{Name: "t3", Engine: "MergeTree", Create: "CREATE TABLE p.t3 (a UInt8) ENGINE = MergeTree"},
		{Name: "t4", Engine: "MergeTree", Create: "CREATE TABLE p.t4 (a UInt8) ENGINE = MergeTree"},
		{Name: "sink", Engine: "Kafka", Create: "CREATE TABLE p.sink (a UInt8) ENGINE = Kafka"},
		{Name: "dh", Engine: "Dictionary", Create: "CREATE DICTIONARY p.dh (a UInt8) PRIMARY KEY a " +
			"SOURCE(HTTP(URL 'http://x' FORMAT 'TSV'))"},
		{
			Name: "m_sink", Engine: engineMV, Create: "CREATE MATERIALIZED VIEW p.m_sink TO p.sink AS SELECT a FROM p.t2",
			FiresOn: []string{"t2"},
		},
		{
			Name: "m_ok", Engine: engineMV, Create: "CREATE MATERIALIZED VIEW p.m_ok TO p.t2 AS SELECT a FROM p.t",
			FiresOn: []string{"t"},
		},
		{Name: "m_dict", Engine: engineMV, Create: "CREATE MATERIALIZED VIEW p.m_dict TO p.t4 AS " +
			"SELECT dictGet('p.dh', 'a', a) AS a FROM p.t3", FiresOn: []string{"t3"}},
	} {
		g.Objects[o.Name] = o
	}
	for _, o := range g.Objects {
		g.scan(o)
	}
	local := func(e string) bool { return e == "MergeTree" }
	for name, want := range map[string]string{
		"t4": "",
		"t":  "the flow writes into sink (engine Kafka)", // t → m_ok → t2 → m_sink → sink
		"t2": "the flow writes into sink (engine Kafka)",
		"t3": "m_dict reads dictionary dh with a source outside this server",
	} {
		if got := g.Unsafe(name, local); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := sortedKeys(g.Fires("t")); fmt.Sprint(got) != "[m_ok m_sink]" {
		t.Errorf("fires %v", got)
	}
}

// The views behind a Buffer fire at its flush, not as part of the insert; the flow
// still reaches what they write into.
func TestFlowBehindBuffer(t *testing.T) {
	g := &Graph{Database: "p", Objects: map[string]*Object{}}
	for _, o := range []*Object{
		{Name: "t", Engine: "MergeTree", Create: "CREATE TABLE p.t (a UInt8) ENGINE = MergeTree"},
		{Name: "dst", Engine: "MergeTree", Create: "CREATE TABLE p.dst (a UInt8) ENGINE = MergeTree"},
		{Name: "buf", Engine: engineBuffer, Create: "CREATE TABLE p.buf (a UInt8) ENGINE = Buffer('p', 'dst', 1, 1, 1, 1, 1, 1, 1)"},
		{Name: "sink", Engine: "Kafka", Create: "CREATE TABLE p.sink (a UInt8) ENGINE = Kafka"},
		{
			Name: "m_buf", Engine: engineMV, Create: "CREATE MATERIALIZED VIEW p.m_buf TO p.buf AS SELECT a FROM p.t",
			FiresOn: []string{"t"},
		},
		{
			Name: "m_dst", Engine: engineMV, Create: "CREATE MATERIALIZED VIEW p.m_dst TO p.sink AS SELECT a FROM p.dst",
			FiresOn: []string{"dst"},
		},
	} {
		g.Objects[o.Name] = o
	}
	for _, o := range g.Objects {
		g.scan(o)
	}
	if got := sortedKeys(g.Fires("t")); fmt.Sprint(got) != "[m_buf]" {
		t.Errorf("fires %v, want [m_buf]", got)
	}
	if got := sortedKeys(g.Fires("dst")); fmt.Sprint(got) != "[m_dst]" {
		t.Errorf("fires on dst %v, want [m_dst]", got)
	}
	if got := g.Unsafe("t", func(e string) bool { return e != "Kafka" }); got != "the flow writes into sink (engine Kafka)" {
		t.Errorf("unsafe %q", got)
	}
}

// A literal with [HIDDEN] matches a literal equal to it with each [HIDDEN] as any text:
// a secret one release shows and another hides (docs/research/SOURCE_INSIGHTS.md, A4).
func TestSameUnhides(t *testing.T) {
	k := &Canonicalizer{}
	kafka := func(pw string) string {
		return "CREATE TABLE k (`a` UInt8) ENGINE = Kafka SETTINGS kafka_broker_list = 'b:9092', kafka_sasl_password = " +
			pw
	}
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{kafka("'s3cr\\'et'"), kafka("'[HIDDEN]'"), true},
		{kafka("'[HIDDEN]'"), kafka("'x'"), true},
		{
			"CREATE TABLE u (`a` UInt8) ENGINE = URL('https://u:p@host/x?X-Amz-Signature=abc', CSV)",
			"CREATE TABLE u (`a` UInt8) ENGINE = URL('https://[HIDDEN]@host/x?X-Amz-Signature=[HIDDEN]', CSV)", true,
		},
		{
			"CREATE TABLE u (`a` UInt8) ENGINE = URL('https://u:p@other/x', CSV)",
			"CREATE TABLE u (`a` UInt8) ENGINE = URL('https://[HIDDEN]@host/x', CSV)", false,
		},
		{kafka("'x'") + ", kafka_topic_list = 'a'", kafka("'[HIDDEN]'") + ", kafka_topic_list = 'b'", false},
	} {
		if got, err := k.Same(t.Context(), tc.a, tc.b); err != nil && tc.same || got != tc.same {
			t.Errorf("Same(%s, %s) = %v, %v; want %v", tc.a, tc.b, got, err, tc.same)
		}
	}
}

// The implicit indexes SHOW CREATE prints after an ALTER on 25.5–25.8 under
// add_minmax_index_for_numeric_columns are dropped; an index of the table stays.
func TestDropImplicitIndexes(t *testing.T) {
	show := "CREATE TABLE p.t\n(\n    `id` UInt64,\n    `f` Float64,\n    INDEX auto_minmax_index_id id TYPE minmax() " +
		"GRANULARITY 1,\n    INDEX ix f TYPE minmax GRANULARITY 4,\n    INDEX auto_minmax_index_f f TYPE minmax() GRANULARITY 1\n)\n" +
		"ENGINE = MergeTree\nORDER BY id\nSETTINGS add_minmax_index_for_numeric_columns = 1, index_granularity = 8192"
	want := "CREATE TABLE p.t\n(\n    `id` UInt64,\n    `f` Float64,\n    INDEX ix f TYPE minmax GRANULARITY 4\n)\n" +
		"ENGINE = MergeTree\nORDER BY id\nSETTINGS add_minmax_index_for_numeric_columns = 1, index_granularity = 8192"
	if got := DropImplicitIndexes(show); got != want {
		t.Errorf("DropImplicitIndexes:\n%s\nwant\n%s", got, want)
	}
	if got := Normalise(show, "p", map[string]bool{"t": true}); got != strings.Replace(want, "p.t", "t", 1) {
		t.Errorf("Normalise:\n%s", got)
	}
}
