package ddl

import (
	"errors"
	"fmt"
	"strings"
	"testing"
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
		{"CREATE TABLE xprobe.t1 (a String) ENGINE = Memory", "probe", "CREATE TABLE xprobe.t1 (a String) ENGINE = Memory"},
		// A database named like a column: only names of objects lose the qualification.
		{
			"CREATE VIEW events.v\n(\n    `events.name` Array(String)\n)\nAS SELECT\n    events.name,\n" +
				"    dictGet('events.d', 'v', id) AS n,\n    'events.name' AS s\nFROM events.t1",
			"events",
			"CREATE VIEW v\n(\n    `events.name` Array(String)\n)\nAS SELECT\n    events.name,\n" +
				"    dictGet('d', 'v', id) AS n,\n    'events.name' AS s\nFROM t1",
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

func TestClassify(t *testing.T) {
	tables := []Table{
		{Name: "d", Engine: "Dictionary"},
		{Name: "k", Engine: "Kafka", Dependents: []string{"mv"}},
		{Name: "mv", Engine: "MaterializedView"},
		{Name: "rmv", Engine: "MaterializedView"},
		{Name: "t1", Engine: "ReplicatedReplacingMergeTree", Dependents: []string{"v"}},
		{Name: "t2", Engine: "ReplicatedReplacingMergeTree", Dependents: []string{"rmv", "out_mv"}},
		{Name: "v", Engine: "View"},
		{Name: "out", Engine: "Kafka"},
		{Name: "out_mv", Engine: "MaterializedView"},
		{Name: "s3", Engine: "S3"},
	}
	ddl := map[string]string{
		"mv": showMV, "rmv": showRMV, "out_mv": "CREATE MATERIALIZED VIEW probe.out_mv TO probe.out (`id` UInt64) AS SELECT id FROM probe.t2",
	}
	want := map[string]Kind{
		"d": KindDict, "k": KindSource, "mv": KindSourceMV, "rmv": KindRMV, "t1": KindTable, "t2": KindTable,
		"v": KindView, "out": KindSink, "out_mv": KindSinkMV, "s3": KindSource,
	}
	got := Classify(tables, ddl)
	for n, k := range want {
		if got[n] != k {
			t.Errorf("%s: got %s, want %s", n, got[n], k)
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
				"QUERY '\n  SELECT id FROM `${CH_DB}`.t1 JOIN ${CH_DB}.t2 USING id WHERE s = \\'a\\\\nb\\' AND d = \\'probe\\'\n'));\n",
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

	if _, err := Transform(showDict, TransformOptions{DB: "probe"}); !errors.Is(err, ErrHiddenPassword) {
		t.Fatalf("want ErrHiddenPassword, got %v", err)
	}
}

// TestLockDDL: the values the project marks as environment-dependent become
// placeholders; a literal ${ is escaped.
func TestLockDDL(t *testing.T) {
	broker, err := CompileRule(`kafka_broker_list = '[^']*'`, `kafka_broker_list = '${KAFKA_BROKER_LIST}'`)
	if err != nil {
		t.Fatal(err)
	}
	in := "CREATE TABLE k\n(\n    `id` UInt64 DEFAULT '${x}'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.limits'"
	want := "CREATE TABLE k\n(\n    `id` UInt64 DEFAULT '$${x}'\n)\nENGINE = Kafka\n" +
		"SETTINGS kafka_broker_list = '${KAFKA_BROKER_LIST}', kafka_topic_list = '${TOPIC_PREFIX}limits'"
	if got := LockDDL(in, []Rule{broker}, []Var{{Name: "TOPIC_PREFIX", Value: "dev."}}); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestReverseVars(t *testing.T) {
	vars := []Var{
		{Name: "TOPIC_PREFIX", Value: "dev."}, {Name: "GROUP_PREFIX", Value: "dev.grp-"}, {Name: "EMPTY", Value: ""},
	}
	in := "CREATE TABLE k (`dev.x` UInt8) ENGINE = Kafka SETTINGS kafka_topic_list = 'dev.limits', " +
		"kafka_group_name = 'dev.grp-dwh'"
	want := "CREATE TABLE k (`dev.x` UInt8) ENGINE = Kafka SETTINGS kafka_topic_list = '${TOPIC_PREFIX}limits', " +
		"kafka_group_name = '${GROUP_PREFIX}dwh'"
	if got := ReverseVars(in, vars); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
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

func TestTreeRefs(t *testing.T) {
	// EXPLAIN QUERY TREE of ClickHouse 25.3 (native protocol: quotes unescaped).
	lines := []string{
		"QUERY id: 0",
		"  PROJECTION",
		"    LIST id: 1, nodes: 2",
		"      FUNCTION id: 4, function_name: dictGet, function_type: ordinary, result_type: String",
		"        ARGUMENTS",
		"          LIST id: 5, nodes: 3",
		"            CONSTANT id: 6, constant_value: 'probe.d', constant_value_type: String",
		"            CONSTANT id: 7, constant_value: 'v', constant_value_type: String",
		"      FUNCTION id: 9, function_name: concat, function_type: ordinary, result_type: String",
		"        ARGUMENTS",
		"          LIST id: 10, nodes: 1",
		"            CONSTANT id: 11, constant_value: 'probe.not_a_ref', constant_value_type: String",
		"  JOIN TREE",
		"    JOIN id: 12, strictness: ALL, kind: INNER",
		"      LEFT TABLE EXPRESSION",
		"        TABLE id: 3, alias: __table1, table_name: probe.t1",
		"      RIGHT TABLE EXPRESSION",
		"        TABLE_FUNCTION id: 13, alias: __table2, table_function_name: dictionary",
		"          ARGUMENTS",
		`            LIST id: 14, nodes: 1`,
		`            CONSTANT id: 15, constant_value: \'d2\', constant_value_type: String`,
		"  WHERE",
		"    FUNCTION id: 16, function_name: in, function_type: ordinary, result_type: UInt8",
		"      TABLE id: 17, table_name: other.t9",
		"      TABLE id: 18, alias: __table4, table_name: probe.v",
		"      TABLE_FUNCTION id: 19, alias: __table5, table_function_name: probe.pv",
		"      TABLE_FUNCTION id: 20, alias: __table6, table_function_name: pv2",
		"      TABLE_FUNCTION id: 21, alias: __table7, table_function_name: other.pv",
	}
	got := treeRefs(lines, "probe")
	want := []string{"d", "t1", "d2", "", "v", "pv", "pv2", ""}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("treeRefs = %q, want %q", got, want)
	}
}

func TestMVTarget(t *testing.T) {
	for ddl, want := range map[string]string{
		showMV:  "probe.t2",
		showRMV: "probe.t1",
		"CREATE MATERIALIZED VIEW probe.x TO probe.`a b` (`id` UInt64) AS SELECT 1":                       "probe.a b",
		"CREATE MATERIALIZED VIEW `p``q`.x REFRESH EVERY 1 HOUR TO `p``q`.t (`id` UInt64) AS SELECT 1":    "p`q.t",
		"CREATE MATERIALIZED VIEW probe.x (`id` UInt64) ENGINE = MergeTree ORDER BY id AS SELECT 1 TO":    "",
		"CREATE MATERIALIZED VIEW probe.x REFRESH EVERY 1 HOUR (`id` UInt64) ENGINE = Memory AS SELECT 1": "",
	} {
		if got := mvTargetRef(ddl); got != want {
			t.Errorf("mvTargetRef(%q) = %q, want %q", ddl, got, want)
		}
	}
}
