package ddl

import (
	"reflect"
	"testing"
)

// The places a portable dump keeps as written but lists, and the setting a Nested column
// needs.
func TestPortableOfKeptAndNested(t *testing.T) {
	kafka := "CREATE TABLE IF NOT EXISTS k (id UInt64)\nENGINE = Kafka\nSETTINGS kafka_broker_list = 'b:9092', " +
		"kafka_topic_list = 'orders', kafka_group_name = 'g', kafka_format = 'JSONEachRow';\n"
	p := PortableOf("k", "Kafka", kafka, "")
	kept := make([]string, 0, len(p.Kept))
	for _, k := range p.Kept {
		kept = append(kept, k.Address+"="+k.Value)
	}
	want := []string{"setting.kafka_topic_list=orders", "setting.kafka_group_name=g"}
	if !reflect.DeepEqual(kept, want) {
		t.Errorf("kept: got %v, want %v", kept, want)
	}
	nested := "CREATE TABLE IF NOT EXISTS t\n(\n    `id` UInt64,\n    `n` Nested(a UInt8)\n)\nENGINE = MergeTree\nORDER BY id;\n"
	deps := PortableOf("t", "MergeTree", nested, "").Dependencies
	if len(deps) != 1 || deps[0].Kind != "setting" || deps[0].Name != "flatten_nested = 0" {
		t.Errorf("nested: got %v", deps)
	}
}

func TestNamesDatabase(t *testing.T) {
	cases := map[string]bool{
		"CREATE DICTIONARY IF NOT EXISTS d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'src' TABLE 't')) " +
			"LIFETIME(0) LAYOUT(FLAT());\n": true,
		"CREATE VIEW IF NOT EXISTS v AS SELECT dictGet('src.d', 'x', id) FROM t;\n":  true,
		"CREATE TABLE IF NOT EXISTS t (id UInt64) ENGINE = MergeTree ORDER BY id;\n": false,
		"CREATE VIEW IF NOT EXISTS v AS SELECT 'source' AS s FROM t;\n":              false,
		"CREATE DICTIONARY IF NOT EXISTS d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'other' " +
			"TABLE 't')) LIFETIME(0) LAYOUT(FLAT());\n": false,
	}
	for sql, want := range cases {
		if got := NamesDatabase(sql, "src", map[string]bool{"t": true, "d": true, "v": true}, ""); got != want {
			t.Errorf("%s: got %v, want %v", sql, got, want)
		}
	}
}

// The texts that still hold the name of the database: as a word, once each.
func TestDatabaseTexts(t *testing.T) {
	sql := "CREATE VIEW IF NOT EXISTS v AS SELECT 'src' AS a, 'src' AS b, 'src.t' AS c, 'srcs' AS d, 'a_src' AS e, " +
		"src AS f FROM t COMMENT 'of src';\n"
	if got, want := DatabaseTexts(sql, "src"), []string{"src", "src.t", "of src"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := DatabaseTexts(sql, ""); got != nil {
		t.Errorf("without a database: %q", got)
	}
}
