package ddl

import (
	"errors"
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
	cases := []struct{ in, db, want string }{
		{showTable, "probe", "CREATE TABLE t1 ( `id` UInt64, `v` UInt32 ) ENGINE = ReplicatedReplacingMergeTree() " +
			"ORDER BY id SETTINGS index_granularity = 8192"},
		{showRMV, "probe", "CREATE MATERIALIZED VIEW rmv REFRESH EVERY 1 HOUR APPEND TO t1 ( `id` UInt64, `v` UInt32 ) " +
			"AS SELECT id, v FROM t2"},
		{showDict, "probe", "CREATE DICTIONARY d ( `id` UInt64, `v` UInt32 ) PRIMARY KEY id SOURCE(CLICKHOUSE(TABLE 't1' " +
			"DB '<db>' USER 'default' PASSWORD '' QUERY 'SELECT id, v FROM t1')) LIFETIME(MIN 0 MAX 300) LAYOUT(HASHED())"},
		{
			"CREATE VIEW `my-db`.v AS SELECT 1 FROM `my-db`.`t` JOIN default.x USING id JOIN probe.y", "my-db",
			"CREATE VIEW v AS SELECT 1 FROM `t` JOIN x USING id JOIN probe.y",
		},
		{
			"SOURCE(CLICKHOUSE(QUERY '  SELECT 1\\n ' INVALIDATE_QUERY ' SELECT 2 '))", "x",
			"SOURCE(CLICKHOUSE(QUERY 'SELECT 1' INVALIDATE_QUERY 'SELECT 2'))",
		},
		{"CREATE TABLE xprobe.t (a String) ENGINE = Memory", "probe", "CREATE TABLE xprobe.t (a String) ENGINE = Memory"},
	}
	for _, c := range cases {
		if got := Normalise(c.in, c.db); got != c.want {
			t.Errorf("Normalise(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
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

func TestLockHashIgnoresEnvironment(t *testing.T) {
	broker, err := CompileRule(`kafka_broker_list = '[^']*'`, `kafka_broker_list = '${KAFKA_BROKER_LIST}'`)
	if err != nil {
		t.Fatal(err)
	}
	prod := "CREATE TABLE prod.k\n(\n    `id` UInt64\n)\nENGINE = Kafka SETTINGS kafka_broker_list = 'prod-kafka:9092'"
	local := "CREATE TABLE local.k\n(\n    `id` UInt64\n)\nENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092'"
	rules := []Rule{broker}
	if LockHash(prod, "prod", rules, nil) != LockHash(local, "local", rules, nil) {
		t.Fatal("hashes differ")
	}
	if LockHash(prod, "prod", nil, nil) == LockHash(local, "local", nil, nil) {
		t.Fatal("without rules the broker list must matter")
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

// TestLockHashWithVars: the hash is the same for other values of dump.vars and for an
// empty value, but a change outside the values still changes it.
func TestLockHashWithVars(t *testing.T) {
	ddl := func(db, topicPrefix, group string) string {
		return "CREATE TABLE " + db + ".k\n(\n    `id` UInt64\n)\nENGINE = Kafka SETTINGS kafka_topic_list = '" +
			topicPrefix + "limits.v2', kafka_group_name = '" + group + "'"
	}
	hash := func(db, prefix, group, topic string) string {
		return LockHash(ddl(db, prefix+topic, group+"dwh-v2"), db, nil, []Var{
			{Name: "KAFKA_CONSUMER_TOPIC_PREFIX", Value: prefix}, {Name: "KAFKA_GROUP_PREFIX", Value: group},
		})
	}
	local := hash("local", "dev.", "local.", "")
	if prod := hash("prod", "prod.", "", ""); prod != local {
		t.Fatal("hash depends on the values of dump.vars")
	}
	if changed := hash("prod", "prod.", "", "x"); changed == local {
		t.Fatal("a changed topic must change the hash")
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
