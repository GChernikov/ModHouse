package ddl

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/sqlfile"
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
			"SELECT * FROM v(p = 1), `v`(p = 2), `y.v`(p = 3), `x.v` AS c",
		},
		// The database argument of Distributed, Buffer, Merge; other databases stay.
		{
			"ENGINE = Distributed('default', 'x', 't1', rand())\nENGINE = Distributed('default', 'y', 't1')\n" +
				"ENGINE = Buffer('x', 't1', 1, 10, 100, 10000, 1000000, 10000000, 100000000)\nENGINE = Merge('x', '^t')", "x",
			"ENGINE = Distributed('default', '<db>', 't1', rand())\nENGINE = Distributed('default', 'y', 't1')\n" +
				"ENGINE = Buffer('<db>', 't1', 1, 10, 100, 10000, 1000000, 10000000, 100000000)\nENGINE = Merge('<db>', '^t')",
		},
		// Engine arguments that are not path and replica stay.
		{
			"SELECT k FROM cluster('c', 'x', 't') JOIN remote('h', 'y', 't') USING k", "x",
			"SELECT k FROM cluster('c', '<db>', 't') JOIN remote('h', 'y', 't') USING k",
		},
		{"ENGINE = ReplicatedMergeTree", "x", "ENGINE = ReplicatedMergeTree"},
		{
			"ENGINE = ReplicatedVersionedCollapsingMergeTree(sign, ver)", "x",
			"ENGINE = ReplicatedVersionedCollapsingMergeTree(sign, ver)",
		},
	}
	for _, c := range cases {
		got, _ := Normalise(c.in, c.db, objects)
		if got != c.want {
			t.Errorf("Normalise(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
		if again, _ := Normalise(got, c.db, objects); again != got {
			t.Errorf("not idempotent:\n%q\n%q", got, again)
		}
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
	for _, c := range []struct{ a, b, want string }{
		{"x\ny", "w\nx\ny\nz", "+ w\n  x\n  y\n+ z"},
		{"w\nx\ny", "x", "- w\n  x\n- y"},
		{"a\nb", "c\nd", "- a\n- b\n+ c\n+ d"},
		{"", "a", "- \n+ a"},
	} {
		if got := LineDiff(c.a, c.b); got != c.want {
			t.Errorf("LineDiff(%q, %q)\n got %q\nwant %q", c.a, c.b, got, c.want)
		}
	}
}

func TestKindOf(t *testing.T) {
	for _, tc := range []struct{ engine, create, want string }{
		{"Dictionary", "CREATE DICTIONARY probe.d (`k` UInt64) PRIMARY KEY k SOURCE(NULL()) LAYOUT(FLAT()) LIFETIME(0)", kind.Dict},
		{"Dictionary", "CREATE TABLE probe.td (`k` UInt64) ENGINE = Dictionary(probe.d)", kind.Table},
		{"Kafka", "CREATE TABLE probe.k (`id` UInt64) ENGINE = Kafka SETTINGS kafka_format = 'JSONEachRow'", kind.Table},
		{"MaterializedView", showMV, kind.MV},
		{"MaterializedView", showRMV, kind.RMV},
		{"View", "CREATE VIEW probe.v (`id` UInt64) AS SELECT id FROM probe.t", kind.View},
		{"LiveView", "CREATE LIVE VIEW probe.lv AS SELECT 1", kind.Other},
		{"WindowView", "CREATE WINDOW VIEW probe.wv AS SELECT 1", kind.Other},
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
	objects := map[string]bool{"t": true, "t1": true, "t2": true, "k": true, "d": true, "pv": true}
	cluster := func(name string) TransformOptions {
		return TransformOptions{
			DB: "probe", Name: name, Objects: objects, OnCluster: "{cluster}", Rules: []Rule{broker, topic, pw},
		}
	}
	written := "'/x/{shard}/{database}/{table}', '{replica}'"
	cases := []struct {
		name string
		in   string
		o    TransformOptions
		want string
	}{
		{"replicated table", showTable, cluster("t1"), "CREATE TABLE IF NOT EXISTS t1 ON CLUSTER '{cluster}'\n(\n    `id` UInt64,\n" +
			"    `v` UInt32\n)\nENGINE = ReplicatedReplacingMergeTree('/clickhouse/{cluster}/{shard}/{database}/t1-{uuid}', " +
			"'{replica}', v)\nORDER BY id\nSETTINGS index_granularity = 8192;\n"},
		{
			"template", showTable,
			TransformOptions{DB: "probe", Name: "t1", Objects: objects, ReplicatedArgs: "'/t/{table}', '{replica}'"},
			"CREATE TABLE IF NOT EXISTS t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"ENGINE = ReplicatedReplacingMergeTree('/t/{table}', '{replica}', v)\nORDER BY id\nSETTINGS index_granularity = 8192;\n",
		},
		{
			"omit defaults", showTable,
			TransformOptions{
				DB: "probe", Name: "t1", Objects: objects, ReplicatedArgs: OmitReplicatedArgs,
				DefaultReplicaPath: "/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}", DefaultReplicaName: "{replica}",
			},
			"CREATE TABLE IF NOT EXISTS t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"ENGINE = ReplicatedReplacingMergeTree(v)\nORDER BY id\nSETTINGS index_granularity = 8192;\n",
		},
		{
			"omit, not defaults", showTable,
			TransformOptions{
				DB: "probe", Name: "t1", Objects: objects, ReplicatedArgs: OmitReplicatedArgs,
				DefaultReplicaPath: "/clickhouse/tables/{uuid}/{shard}", DefaultReplicaName: "{replica}",
			},
			"CREATE TABLE IF NOT EXISTS t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"ENGINE = ReplicatedReplacingMergeTree('/clickhouse/{cluster}/{shard}/{database}/t1-{uuid}', '{replica}', v)\n" +
				"ORDER BY id\nSETTINGS index_granularity = 8192;\n",
		},
		{
			"defined without arguments", strings.Replace(showTable, "', v)", "')", 1),
			TransformOptions{DB: "probe", Name: "t1", Objects: objects, ReplicatedArgs: "'/t', 'r'", Defined: new(string)},
			"CREATE TABLE IF NOT EXISTS t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"ENGINE = ReplicatedReplacingMergeTree\nORDER BY id\nSETTINGS index_granularity = 8192;\n",
		},
		{
			"defined with arguments", showTable,
			TransformOptions{DB: "probe", Name: "t1", Objects: objects, ReplicatedArgs: OmitReplicatedArgs, Defined: &written},
			"CREATE TABLE IF NOT EXISTS t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"ENGINE = ReplicatedReplacingMergeTree('/x/{shard}/{database}/{table}', '{replica}', v)\n" +
				"ORDER BY id\nSETTINGS index_granularity = 8192;\n",
		},
		{"kafka", showKafka, cluster("k"), "CREATE TABLE IF NOT EXISTS k ON CLUSTER '{cluster}'\n(\n    `id` UInt64\n)\nENGINE = Kafka\n" +
			"SETTINGS kafka_broker_list = '${KAFKA_BROKER_LIST}', kafka_topic_list = '${TOPIC_PREFIX}topic', " +
			"kafka_group_name = 'grp', kafka_format = 'JSONEachRow', kafka_num_consumers = 1;\n"},
		{
			"rmv without cluster", showRMV,
			TransformOptions{DB: "probe", Name: "rmv", Objects: objects},
			"CREATE MATERIALIZED VIEW IF NOT EXISTS rmv\nREFRESH EVERY 1 HOUR APPEND TO t1\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
				"AS SELECT\n    id,\n    v\nFROM t2;\n",
		},
		{"mv", showMV, cluster("mv"), "CREATE MATERIALIZED VIEW IF NOT EXISTS mv ON CLUSTER '{cluster}' TO t2\n(\n    `id` UInt64,\n" +
			"    `v` UInt8\n)\nAS SELECT\n    id,\n    1 AS v\nFROM k;\n"},
		{"view", showView + " AND x = '${y}'", cluster("v"), "CREATE OR REPLACE VIEW v ON CLUSTER '{cluster}'\n(\n    `id` UInt64\n)\n" +
			"AS SELECT id\nFROM t1\nWHERE id > 1 AND x = '$${y}';\n"},
		{"dict", showDict, cluster("d"), "CREATE DICTIONARY IF NOT EXISTS d ON CLUSTER '{cluster}'\n(\n    `id` UInt64,\n    `v` UInt32\n)\n" +
			"PRIMARY KEY id\nSOURCE(CLICKHOUSE(TABLE 't1' DB 'probe' USER 'default' PASSWORD '${CH_PASSWORD}' " +
			"QUERY 'SELECT id, v FROM probe.t1'))\nLIFETIME(MIN 0 MAX 300)\nLAYOUT(HASHED());\n"},
		{
			"dict with database var", "CREATE DICTIONARY probe.d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'probe' " +
				"QUERY '\\n  SELECT id FROM `probe`.t1 JOIN probe.t2 USING id WHERE s = \\'a\\\\nb\\' AND d = \\'probe\\'\\n'))",
			TransformOptions{DB: "probe", Name: "d", Objects: objects, DatabaseVar: "CH_DB"},
			"CREATE DICTIONARY IF NOT EXISTS d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB '${CH_DB}' " +
				"QUERY '\n  SELECT id FROM `${CH_DB}`.t1 JOIN ${CH_DB}.t2 USING id WHERE s = \\'a\\\\nb\\' AND d = \\'${CH_DB}\\'\n'));\n",
		},
		{
			"parameterised view calls keep the database", "CREATE MATERIALIZED VIEW probe.r\nREFRESH EVERY 1 HOUR TO probe.t\n" +
				"(\n    `k` UInt64\n)\nAS SELECT k\nFROM probe.pv(n = 1) AS a, `probe`.`pv`(n = 2) AS b, `probe.pv`(n = 3) AS c, probe.t",
			TransformOptions{DB: "probe", Objects: objects, Name: "r", DatabaseVar: "CH_DB"},
			"CREATE MATERIALIZED VIEW IF NOT EXISTS r\nREFRESH EVERY 1 HOUR TO t\n(\n    `k` UInt64\n)\nAS SELECT k\n" +
				"FROM ${CH_DB}.pv(n = 1) AS a, ${CH_DB}.`pv`(n = 2) AS b, `${CH_DB}.pv`(n = 3) AS c, t;\n",
		},
		{
			// A literal equal to the database is the database only where a database goes.
			"literals named like the database", "CREATE TABLE probe.b AS probe.t ENGINE = Buffer('probe', 't', 1, 1, 1, 1, 1, 1, 1)\n" +
				"SETTINGS kafka_topic_list = 'probe', x = dictGet('probe.d', 'probe', 1)",
			TransformOptions{DB: "probe", Objects: objects, Name: "b", DatabaseVar: "CH_DB"},
			"CREATE TABLE IF NOT EXISTS b AS t ENGINE = Buffer('${CH_DB}', 't', 1, 1, 1, 1, 1, 1, 1)\n" +
				"SETTINGS kafka_topic_list = 'probe', x = dictGet('${CH_DB}.d', 'probe', 1);\n",
		},
		{
			"call without database var", "CREATE VIEW probe.v AS SELECT k FROM probe.pv(n = 1), probe.t",
			TransformOptions{DB: "probe", Objects: objects, Name: "v"},
			"CREATE OR REPLACE VIEW v AS SELECT k FROM probe.pv(n = 1), t;\n",
		},
		{
			"unknown kind", "CREATE LIVE VIEW probe.lv\n(\n    `n` UInt64\n)\nAS SELECT count() AS n\nFROM probe.t1",
			TransformOptions{DB: "probe", Objects: objects, Name: "lv", OnCluster: "{cluster}"},
			"CREATE LIVE VIEW IF NOT EXISTS lv ON CLUSTER '{cluster}'\n(\n    `n` UInt64\n)\nAS SELECT count() AS n\nFROM t1;\n",
		},
		{
			"quoted name", "CREATE VIEW probe.`my view` AS SELECT 1",
			TransformOptions{DB: "probe", Objects: objects, Name: "my view", OnCluster: "c"},
			"CREATE OR REPLACE VIEW `my view` ON CLUSTER 'c' AS SELECT 1;\n",
		},
	}
	for _, c := range cases {
		if got := Transform(c.in, c.o); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}

	// A hidden password stays (rule hidden_secret refuses it); a qualifier of a name
	// that is not an object of the database is not the database: a column of a Nested
	// probe, or a table alias named like it.
	if got := Transform(showDict, TransformOptions{DB: "probe", Name: "d", Objects: objects}); !strings.Contains(got, "'[HIDDEN]'") {
		t.Fatalf("hidden password: %q", got)
	}
	in := "CREATE VIEW probe.v AS SELECT probe.x, probe.t1 FROM probe.t1 AS probe JOIN probe.t2 USING id"
	want := "CREATE OR REPLACE VIEW v AS SELECT probe.x, t1 FROM t1 AS probe JOIN t2 USING id;\n"
	if got := Transform(in, TransformOptions{DB: "probe", Name: "v", Objects: objects}); got != want {
		t.Fatalf("alias:\n got %q\nwant %q", got, want)
	}
}

// TestLockDDL: the project rules become placeholders; a literal ${ is escaped.
func TestLockDDL(t *testing.T) {
	broker, err := CompileRule(`kafka_broker_list = '[^']*'`, `kafka_broker_list = '${KAFKA_BROKER_LIST}'`)
	if err != nil {
		t.Fatal(err)
	}
	in := "CREATE TABLE k\n(\n    `id` UInt64 DEFAULT '${x}'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = 'kafka:9092'"
	want := "CREATE TABLE k\n(\n    `id` UInt64 DEFAULT '$${x}'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = '${KAFKA_BROKER_LIST}'"
	if got := LockDDL(in, []Rule{broker}); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// TestTemplate: the placeholders of the statement that defined an object are written
// into its lock entry where the server shows their values, by position: equal values,
// also a value written as a plain literal, go to their places; a value the server shows
// where the statement does not write it is refused. The canonical DDL of the marked
// statement is Normalise here (the server formats it in Template).
func TestTemplate(t *testing.T) {
	lookup := envsub.MapLookup(map[string]string{
		"B": "kafka:9092", "P": "", "N": "1", "PW": "secret", "DB": "scratch", "SAME": "orders",
	})
	isVar := func(ph envsub.Placeholder) bool { return ph.Name != "DB" }
	template := func(entry, def string, objects map[string]bool) (string, error) {
		m, err := Mark(def, lookup, isVar, "scratch", objects)
		if err != nil {
			return "", err
		}
		n, _ := Normalise(m.SQL, "scratch", objects)

		return m.Place(entry, LockDDL(n, nil))
	}
	def := "CREATE TABLE IF NOT EXISTS ${DB}.k (id UInt64, s String DEFAULT 'kafka') ENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = '${B}', kafka_topic_list = '${P}orders', kafka_group_name = '${P}g',\n" +
		"  kafka_format = 'JSONEachRow', kafka_num_consumers = ${N}, kafka_max_block_size = 1"
	entry := "CREATE TABLE k\n(\n    `id` UInt64,\n    `s` String DEFAULT 'kafka'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'orders', kafka_group_name = 'g', " +
		"kafka_format = 'JSONEachRow', kafka_num_consumers = 1, kafka_max_block_size = 1"
	want := "CREATE TABLE k\n(\n    `id` UInt64,\n    `s` String DEFAULT 'kafka'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = '${B}', kafka_topic_list = '${P}orders', kafka_group_name = '${P}g', " +
		"kafka_format = 'JSONEachRow', kafka_num_consumers = ${N}, kafka_max_block_size = 1"
	got, err := template(entry, def, nil)
	if err != nil || got != want {
		t.Fatalf("got %s, %v\nwant %s", got, err, want)
	}
	dict := "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB '${DB}' USER 'default' " +
		"PASSWORD '${PW}' TABLE 't')) LIFETIME(0) LAYOUT(FLAT())"
	dictEntry := "CREATE DICTIONARY d\n(\n    `id` UInt64\n)\nPRIMARY KEY id\n" +
		"SOURCE(CLICKHOUSE(DB '<db>' USER 'default' PASSWORD '[HIDDEN]' TABLE 't'))\nLIFETIME(MIN 0 MAX 0)\nLAYOUT(FLAT())"
	if got, err = template(dictEntry, dict, nil); err != nil || got != dictEntry {
		t.Fatalf("dictionary: %s, %v", got, err)
	}
	// The SQL of a dictionary query is compared as the canonical DDL normalises it.
	query := "QUERY '\n  SELECT id\n  FROM ${DB}.t WHERE s != \\'${B}\\''"
	qDef := "CREATE DICTIONARY q (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" + query + ")) LIFETIME(0) LAYOUT(FLAT())"
	qEntry := "CREATE DICTIONARY q\n(\n    `id` UInt64\n)\nPRIMARY KEY id\n" +
		"SOURCE(CLICKHOUSE(QUERY 'SELECT id FROM t WHERE s != \\'kafka:9092\\''))\nLIFETIME(MIN 0 MAX 0)\nLAYOUT(FLAT())"
	got, err = template(qEntry, qDef, map[string]bool{"t": true})
	if want := strings.Replace(qEntry, "QUERY 'SELECT id FROM t WHERE s != \\'kafka:9092\\''", query, 1); err != nil ||
		got != want {
		t.Fatalf("query: %s, %v\nwant %s", got, err, want)
	}
	// Equal values: each placeholder at its place.
	for _, c := range []struct{ def, entry, want string }{
		{ // 'orders' is also written as a plain literal
			"CREATE TABLE x (a String DEFAULT 'orders') ENGINE = Kafka SETTINGS kafka_topic_list = '${SAME}'",
			"CREATE TABLE x (`a` String DEFAULT 'orders') ENGINE = Kafka SETTINGS kafka_topic_list = 'orders'",
			"CREATE TABLE x (`a` String DEFAULT 'orders') ENGINE = Kafka SETTINGS kafka_topic_list = '${SAME}'",
		},
		{ // two variables with one value
			"CREATE TABLE x (a String) ENGINE = Kafka SETTINGS kafka_topic_list = '${P}orders', kafka_group_name = '${SAME}'",
			"CREATE TABLE x (`a` String) ENGINE = Kafka SETTINGS kafka_topic_list = 'orders', kafka_group_name = 'orders'",
			"CREATE TABLE x (`a` String) ENGINE = Kafka SETTINGS kafka_topic_list = '${P}orders', kafka_group_name = '${SAME}'",
		},
		{ // empty values, a number equal to a plain one
			"CREATE TABLE x (a String DEFAULT '${P}', b String DEFAULT '') ENGINE = Kafka " +
				"SETTINGS kafka_topic_list = '${P}', kafka_max_block_size = 1, kafka_num_consumers = ${N}",
			"CREATE TABLE x (`a` String DEFAULT '', `b` String DEFAULT '') ENGINE = Kafka " +
				"SETTINGS kafka_topic_list = '', kafka_max_block_size = 1, kafka_num_consumers = 1",
			"CREATE TABLE x (`a` String DEFAULT '${P}', `b` String DEFAULT '') ENGINE = Kafka " +
				"SETTINGS kafka_topic_list = '${P}', kafka_max_block_size = 1, kafka_num_consumers = ${N}",
		},
	} {
		if got, err := template(c.entry, c.def, nil); err != nil || got != c.want {
			t.Errorf("%s:\ngot  %s, %v\nwant %s", c.def, got, err, c.want)
		}
	}
	// The server shows the value where the statement does not write it.
	_, err = template("CREATE TABLE x (`a` String DEFAULT '') ENGINE = Kafka SETTINGS kafka_topic_list = ''",
		"CREATE TABLE x (a String) ENGINE = Kafka SETTINGS kafka_topic_list = '${P}'", nil)
	var te *TemplateError
	if !errors.As(err, &te) || te.Variable != "P" {
		t.Errorf("want a TemplateError of P, got %v", err)
	}
}

// TestAlign: align finds a longest common subsequence (its length by the table of
// LineDiff), its pairs equal and in order.
func TestAlign(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	word := func() []string {
		w := make([]string, rnd.IntN(12))
		for i := range w {
			w[i] = string(rune('a' + rnd.IntN(3)))
		}

		return w
	}
	for range 2000 {
		a, b := word(), word()
		match := align(len(a), len(b), func(i, j int) bool { return a[i] == b[j] })
		n, last := 0, -1
		for i, j := range match {
			if j < 0 {
				continue
			}
			if j <= last || a[i] != b[j] {
				t.Fatalf("%v %v: %v", a, b, match)
			}
			n, last = n+1, j
		}
		lcs := make([][]int, len(a)+1)
		for i := range lcs {
			lcs[i] = make([]int, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		if n != lcs[0][0] {
			t.Fatalf("%v %v: %d matched, LCS %d", a, b, n, lcs[0][0])
		}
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
		"twice": {
			Name: "twice", Create: "CREATE VIEW p.twice AS SELECT dictGet('gone', 'a', 1) AS a, dictGet('gone', 'b', 1) AS b",
		},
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
		"twice: refers to gone (dict), which does not exist",
		"v: dictGet() with a computed name",
		"v: the server records a dependency on d (system.tables.loading_dependencies) that the scan of its DDL does not find",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("problems\n got %q\nwant %q", got, want)
	}
	if n := len(g.Check(map[string]bool{"v": true, "dead": true})); n != 3 {
		t.Errorf("opaque v, dead: %d problems, want 3 (mv, twice)", n)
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
	if got := slices.Sorted(maps.Keys(g.Fires("t"))); fmt.Sprint(got) != "[m_ok m_sink]" {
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
	if got := slices.Sorted(maps.Keys(g.Fires("t"))); fmt.Sprint(got) != "[m_buf]" {
		t.Errorf("fires %v, want [m_buf]", got)
	}
	if got := slices.Sorted(maps.Keys(g.Fires("dst"))); fmt.Sprint(got) != "[m_dst]" {
		t.Errorf("fires on dst %v, want [m_dst]", got)
	}
	if got := g.Unsafe("t", func(e string) bool { return e != "Kafka" }); got != "the flow writes into sink (engine Kafka)" {
		t.Errorf("unsafe %q", got)
	}
}

// A Distributed table: its destination of another database is a write outside the
// scratch database (never probed); behind a Distributed table of several shards the
// views may fire on another server.
func TestFlowBehindDistributed(t *testing.T) {
	g := &Graph{Database: "p", Objects: map[string]*Object{}}
	for _, o := range []*Object{
		{Name: "t_local", Engine: "MergeTree", Create: "CREATE TABLE p.t_local (a UInt8) ENGINE = MergeTree"},
		{Name: "agg", Engine: "MergeTree", Create: "CREATE TABLE p.agg (a UInt8) ENGINE = MergeTree"},
		{Name: "t", Engine: engineDistributed, Create: "CREATE TABLE p.t (a UInt8) ENGINE = Distributed('{cluster}', 'p', 't_local', rand())"},
		{Name: "far", Engine: engineDistributed, Create: "CREATE TABLE p.far (a UInt8) ENGINE = Distributed('c', 'other_db', 't', a)"},
		{
			Name: "m_agg", Engine: engineMV, Create: "CREATE MATERIALIZED VIEW p.m_agg TO p.agg AS SELECT a FROM p.t_local",
			FiresOn: []string{"t_local"},
		},
	} {
		g.Objects[o.Name] = o
	}
	for _, o := range g.Objects {
		g.scan(o)
	}
	local := func(e string) bool { return e == "MergeTree" || e == engineDistributed }
	if got := g.Unsafe("far", local); got != "the flow writes into other_db.t of another database" {
		t.Errorf("unsafe far: %q", got)
	}
	if got := g.Unsafe("t", local); got != "" {
		t.Errorf("unsafe t: %q", got)
	}
	mvs, remote := g.FiresOn("t", map[string]bool{"t": true})
	if len(mvs) != 0 || !remote["m_agg"] {
		t.Errorf("several shards: fires %v, remote %v", mvs, remote)
	}
	if mvs, remote := g.FiresOn("t", map[string]bool{"t": false}); !mvs["m_agg"] || len(remote) != 0 {
		t.Errorf("one shard: fires %v, remote %v", mvs, remote)
	}
	if mvs, _ := g.FiresOn("t_local", map[string]bool{"t": true}); !mvs["m_agg"] {
		t.Errorf("the local table: fires %v", mvs)
	}
	if got := expandMacros(distributedCluster(g.Objects["t"].Create), map[string]string{"cluster": "shop"}); got != "shop" {
		t.Errorf("cluster %q", got)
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
	if got := dropImplicitIndexes(show); got != want {
		t.Errorf("dropImplicitIndexes:\n%s\nwant\n%s", got, want)
	}
	if got, _ := Normalise(show, "p", map[string]bool{"t": true}); got != strings.Replace(want, "p.t", "t", 1) {
		t.Errorf("Normalise:\n%s", got)
	}
}

// TestFiresOn: only materialized views fire; a plain view listed among the dependents
// of a table (ClickHouse PR #92472) gets no edge.
func TestFiresOn(t *testing.T) {
	t.Parallel()
	got := firesOn(map[string][]string{
		"t2": {"mv", "v"},
		"t1": {"mv"},
		"k":  {"mv_k", "v_k"},
		"mv": nil,
	}, map[string]string{
		"t1": "MergeTree", "t2": "MergeTree", "k": "Kafka",
		"mv": engineMV, "mv_k": engineMV, "v": "View", "v_k": "View",
	})
	want := map[string][]string{"mv": {"t1", "t2"}, "mv_k": {"k"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("firesOn = %v, want %v", got, want)
	}
}

// TestTemplateHistory: the placeholders of the statements of a history go where the
// server shows their values, by position; a later statement that writes a slot wins,
// with its placeholder or with a plain value.
func TestTemplateHistory(t *testing.T) {
	lookup := envsub.MapLookup(map[string]string{"B": "kafka:9092", "B2": "kafka2:9092", "P": "dev_", "C": "c"})
	isVar := func(envsub.Placeholder) bool { return true }
	place := func(entry string, stmts ...string) (string, error) {
		var (
			ms []Marked
			cs []string
		)
		for _, s := range stmts {
			m, err := Mark(s, lookup, isVar, "scratch", nil)
			if err != nil {
				return "", err
			}
			n, _ := Normalise(m.SQL, "scratch", nil)
			ms, cs = append(ms, m), append(cs, LockDDL(n, nil))
		}

		return place(entry, ms, cs)
	}
	def := "CREATE TABLE k (id UInt64, s String DEFAULT '${P}s') ENGINE = Kafka SETTINGS kafka_broker_list = '${B}', " +
		"kafka_topic_list = '${P}t' COMMENT '${C}'"
	entry := "CREATE TABLE k (`id` UInt64, `s` String DEFAULT 'dev_s', `v` UInt8) ENGINE = Kafka SETTINGS " +
		"kafka_broker_list = 'kafka2:9092', kafka_topic_list = 'topic' COMMENT 'c'"
	got, err := place(entry, def, "ALTER TABLE k ADD COLUMN v UInt8",
		"ALTER TABLE k MODIFY SETTING kafka_broker_list = '${B2}'",
		"ALTER TABLE k MODIFY SETTING kafka_topic_list = 'topic'")
	want := "CREATE TABLE k (`id` UInt64, `s` String DEFAULT '${P}s', `v` UInt8) ENGINE = Kafka SETTINGS " +
		"kafka_broker_list = '${B2}', kafka_topic_list = 'topic' COMMENT '${C}'"
	if err != nil || got != want {
		t.Fatalf("got %s, %v\nwant %s", got, err, want)
	}
}

// TestAlterCommands: an ALTER as the server formats it (each command in parentheses,
// 25.5 and 26.x) is aligned by its commands only.
func TestAlterCommands(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{
			"ALTER TABLE c ON CLUSTER x (ADD COLUMN `x` Decimal(10, 2) DEFAULT 1), (MODIFY COMMENT 'm')",
			"ADD COLUMN `x` Decimal ( 10 , 2 ) DEFAULT 1 MODIFY COMMENT 'm'",
		},
		{"ALTER TABLE c MODIFY COMMENT 'm'", "MODIFY COMMENT 'm'"},
		{"CREATE TABLE c (x UInt8) ENGINE = Log", "CREATE TABLE c ( x UInt8 ) ENGINE = Log"},
	} {
		toks := alterCommands(sqlfile.LexCode(c.src))
		texts := make([]string, 0, len(toks))
		for _, tok := range toks {
			texts = append(texts, tok.Text)
		}
		if got := strings.Join(texts, " "); got != c.want {
			t.Errorf("%s: %s", c.src, got)
		}
	}
}

// A lock older than the files: an MV still fires on a table no file creates. The graph
// leaves the table out instead of failing on it.
func TestGraphOfStaleLock(t *testing.T) {
	locked := []Locked{{
		Name: "mv", Kind: kind.MV, FiresOn: []string{"gone"},
		DDL: "CREATE MATERIALIZED VIEW mv TO t AS SELECT 1 AS x FROM gone",
	}, {Name: "t", Kind: kind.Table, DDL: "CREATE TABLE t (x UInt8) ENGINE = MergeTree ORDER BY x"}}
	g := GraphOf("db", locked)
	if fires := g.Objects["mv"].FiresOn; len(fires) != 0 {
		t.Fatalf("fires on %v", fires)
	}
	cc := ClassConfig{Passive: func(string) bool { return true }, Streaming: func(string) bool { return false }}
	if got := g.Classes(cc); got["mv"].Class != Initiator {
		t.Fatalf("class %+v", got["mv"])
	}
	if !slices.Equal(locked[0].FiresOn, []string{"gone"}) {
		t.Fatalf("the input changed: %v", locked[0].FiresOn)
	}
}
