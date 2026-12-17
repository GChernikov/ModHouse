package sqlfile

import (
	"slices"
	"strconv"
	"testing"

	"github.com/gchernikov/modhouse/internal/envsub"
)

// placesOf returns the places of the one statement of src as "address=text".
func placesOf(t *testing.T, src string) []string {
	t.Helper()
	sts := Statements(src)
	if len(sts) != 1 {
		t.Fatalf("%d statements in %s", len(sts), src)
	}
	places := Places(sts[0])
	out := make([]string, 0, len(places))
	for _, p := range places {
		out = append(out, p.Address+"="+src[p.Off:p.End])
	}

	return out
}

func TestPlaces(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      []string
	}{
		{
			"table settings, ttl and engine as written",
			"CREATE TABLE t (id UInt64, d Date TTL d + INTERVAL 1 DAY, s String SETTINGS (max_compress_block_size = 1)) " +
				"ENGINE = ReplicatedMergeTree('/ch/${ENV}/{shard}/t', '{replica}') ORDER BY id " +
				"TTL d + INTERVAL ${N} DAY DELETE, d + INTERVAL 7 DAY TO DISK 'cold' " +
				"SETTINGS parts_to_throw_insert = ${M}, storage_policy = 'tiered', ratio = 0.95 COMMENT 'c'",
			[]string{
				"engine.0='/ch/${ENV}/{shard}/t'", "engine.1='{replica}'",
				"ttl=d + INTERVAL ${N} DAY DELETE, d + INTERVAL 7 DAY TO DISK 'cold'",
				"setting.parts_to_throw_insert=${M}", "setting.storage_policy='tiered'", "setting.ratio=0.95",
			},
		},
		{
			"as the server prints it",
			"CREATE TABLE db.t (`id` UInt64, `d` Date) ENGINE = MergeTree PARTITION BY toYYYYMM(d) ORDER BY id " +
				"TTL d + toIntervalDay(30), d + toIntervalDay(7) TO DISK 'default' SETTINGS index_granularity = 8192",
			[]string{
				"ttl=d + toIntervalDay(30), d + toIntervalDay(7) TO DISK 'default'",
				"setting.index_granularity=8192",
			},
		},
		{
			"clauses in another order",
			"CREATE TABLE t (id UInt64, d Date) ENGINE = MergeTree TTL d + INTERVAL 1 DAY ORDER BY id",
			[]string{"ttl=d + INTERVAL 1 DAY"},
		},
		{
			"engine arguments: only those of the environment, only values",
			"CREATE TABLE t (id UInt64) ENGINE = Distributed('${CLUSTER}', currentDatabase(), 'src', rand())",
			[]string{"engine.0='${CLUSTER}'"},
		},
		{
			"an expression is no value",
			"CREATE TABLE t (id UInt64) ENGINE = Distributed(concat('a', '${C}'), db, src)", nil,
		},
		{"MySQL host, user and password", "CREATE TABLE t (id UInt64) ENGINE = MySQL('${H}:3306', 'db', 't', " +
			"'${U}', '${PW}')", []string{"engine.0='${H}:3306'", "engine.3='${U}'", "engine.4='${PW}'"}},
		{"an engine of no resource", "CREATE TABLE t (id UInt64) ENGINE = Buffer(db, t, 1, 2, 3, 4, 5, 6, 7)", nil},
		{"Kafka settings", "CREATE TABLE k (s String) ENGINE = Kafka SETTINGS kafka_broker_list = '${B}', " +
			"kafka_topic_list = '${P}orders'", []string{
			"setting.kafka_broker_list='${B}'",
			"setting.kafka_topic_list='${P}orders'",
		}},
		{
			"the SETTINGS of a query are not those of the table",
			"CREATE TABLE t ENGINE = MergeTree ORDER BY id AS SELECT 1 AS id SETTINGS max_threads = 2", nil,
		},
		{
			"a setting written as an expression is no value",
			"CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N} * 2", nil,
		},
		{
			"dictionary source keys",
			"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'h' PORT ${P} USER 'u' " +
				"PASSWORD '${PW}' DB '${CH_DB}' TABLE 't' QUERY 'SELECT 1')) LIFETIME(300) LAYOUT(HASHED())",
			[]string{
				"source.host='h'", "source.port=${P}", "source.user='u'", "source.password='${PW}'",
				"source.db='${CH_DB}'",
			},
		},
		{
			"names of several tokens", "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" +
				"HOST 'h' PORT ${m.d-2Ec.source.port} USER 'u')) LIFETIME(300) LAYOUT(HASHED())",
			[]string{"source.host='h'", "source.port=${m.d-2Ec.source.port}", "source.user='u'"},
		},
		{
			"a setting by its own variable", "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id " +
				"SETTINGS a = ${1m.t.setting.a}, b = 1", []string{"setting.a=${1m.t.setting.a}", "setting.b=1"},
		},
		{
			"a malformed name is no value", "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id " +
				"SETTINGS a = ${m..a}", nil,
		},
		{
			"a nested list of a source is none", "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id " +
				"SOURCE(HTTP(url '${U}' format 'TSV' headers(header(name 'X' value '${T}')))) LIFETIME(0) LAYOUT(FLAT())",
			[]string{"source.url='${U}'"},
		},
		{"a view has none", "CREATE VIEW v AS SELECT '${A}' AS a SETTINGS max_threads = 2", nil},
		{
			"MODIFY SETTING of several", "ALTER TABLE t MODIFY SETTING a = ${N}, b = 'x', ADD COLUMN c UInt8",
			[]string{"setting.a=${N}", "setting.b='x'"},
		},
		{
			"a word as the value of a setting", "ALTER TABLE t MODIFY SETTING write_final_mark = true",
			[]string{"setting.write_final_mark=true"},
		},
		{
			"MODIFY TTL of several elements", "ALTER TABLE t ON CLUSTER '${C}' MODIFY TTL d + INTERVAL ${N} DAY, " +
				"d + INTERVAL 1 DAY TO VOLUME 'v', RESET SETTING a",
			[]string{"on_cluster='${C}'", "ttl=d + INTERVAL ${N} DAY, d + INTERVAL 1 DAY TO VOLUME 'v'"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := placesOf(t, c.src); !slices.Equal(got, c.want) {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestMisplaced(t *testing.T) {
	isVar := func(ph envsub.Placeholder) bool { return ph.Name != "CH_DB" }
	for _, c := range []struct {
		name, src string
		want      []string // name:line
	}{
		{"every allowed place", "CREATE TABLE t (id UInt64, d Date) ENGINE = Distributed('${C}', db, src) " +
			"SETTINGS a = ${N}", nil},
		{
			"a column, a comment and the database variable",
			"CREATE TABLE t (id UInt64, c String DEFAULT '${A}' COMMENT 'x${B}', e String DEFAULT '${CH_DB}')\n" +
				"ENGINE = MergeTree ORDER BY id COMMENT 'of ${E}'",
			[]string{"A:1", "B:1", "E:2"},
		},
		{"code outside the TTL", "CREATE TABLE t (id Decimal(${P}, 2)) ENGINE = MergeTree ORDER BY id", []string{"P:1"}},
		{"code inside the TTL", "CREATE TABLE t (d Date) ENGINE = MergeTree ORDER BY d TTL d + INTERVAL ${N} DAY", nil},
		{
			"the query of a view", "CREATE VIEW v AS SELECT dictGet('${CH_DB}.d', 'x', id) FROM t WHERE e = '${ENV}'",
			[]string{"ENV:1"},
		},
		{"a dictionary query", "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(PASSWORD '${PW}' " +
			"QUERY 'SELECT id FROM ${T}')) LIFETIME(0) LAYOUT(FLAT())", []string{"T:1"}},
		{
			"ALTER: a column, not a setting", "ALTER TABLE t MODIFY SETTING a = '${A}', MODIFY COLUMN c DEFAULT '${B}'",
			[]string{"B:1"},
		},
		{"ALTER: a mutation writes data", "ALTER TABLE t UPDATE c = '${A}' WHERE 1, DELETE WHERE e = '${B}'", nil},
		{"data and access are no schema", "INSERT INTO t VALUES ('${A}')", nil},
		{"ALTER USER", "ALTER USER u IDENTIFIED BY '${PW}'", nil},
		{"an identifier", "CREATE TABLE `${P}orders` (id UInt64) ENGINE = Memory", []string{"P:1"}},
		{
			"CREATE … AS: no place after AS", "CREATE TABLE c AS t ENGINE = Kafka SETTINGS kafka_broker_list = '${B}'",
			[]string{"B:1"},
		},
		{
			"REPLACE TABLE: no place", "REPLACE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}",
			[]string{"N:1"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			sts := Statements(c.src)
			var got []string
			for _, m := range Misplaced(sts[0], isVar) {
				got = append(got, m.Name+":"+strconv.Itoa(m.Line))
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestCommands(t *testing.T) {
	st := Statements("ALTER TABLE t MODIFY SETTING a = 1, b = 2, MODIFY TTL d + INTERVAL 1 DAY, d + INTERVAL 2 DAY, " +
		"ADD COLUMN c UInt8")[0]
	cmds := Commands(st)
	got := make([]string, 0, len(cmds))
	for _, c := range cmds {
		got = append(got, st.Tokens[c[0]].Text+"…"+st.Tokens[c[1]-1].Text)
	}
	want := []string{"MODIFY…2", "MODIFY…DAY", "ADD…UInt8"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
