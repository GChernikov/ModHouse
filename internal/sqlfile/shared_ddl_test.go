package sqlfile

import (
	"reflect"
	"testing"
)

func TestSharedDDLClauses(t *testing.T) {
	for _, c := range []struct {
		sql, engine string
		names       []string
	}{
		{"CREATE TABLE t (id UInt64) ENGINE=Memory AS SELECT 1 SETTINGS max_threads=2", "Memory", nil},
		{"CREATE TABLE t (id UInt64) ENGINE=MergeTree ORDER BY id SETTINGS a=disk(type='local',path='/tmp'), b=2 COMMENT 'c'", "MergeTree", []string{"a", "b"}},
		{"CREATE TABLE t AS other ENGINE=Kafka SETTINGS kafka_broker_list='b'", "Kafka", nil},
	} {
		st := Statements(c.sql)[0]
		if got := EngineOf(st); got != c.engine {
			t.Errorf("engine %q want %q: %s", got, c.engine, c.sql)
		}
		var names []string
		for _, s := range TableSettings(st) {
			names = append(names, s.Name)
		}
		if !reflect.DeepEqual(names, c.names) {
			t.Errorf("settings %v want %v: %s", names, c.names, c.sql)
		}
	}
}

func TestSharedObjectPairs(t *testing.T) {
	st := Statements("RENAME TABLE db.a TO db.b, db.c TO d ON CLUSTER x")[0]
	if got := RenamedTables(st); !reflect.DeepEqual(got, [][2]string{{"a", "b"}, {"c", "d"}}) {
		t.Fatal(got)
	}
	if got := Changes(st); !reflect.DeepEqual(got, []Name{{"db", "a"}, {"db", "b"}, {"db", "c"}, {"", "d"}}) {
		t.Fatal(got)
	}
}

func TestNestedSourceIsNotCollection(t *testing.T) {
	st := Statements("CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(HTTP(URL 'https://example.invalid' FORMAT 'TSV' HEADERS(HEADER(NAME 'Authorization' VALUE 'dummy')))) LIFETIME(0) LAYOUT(FLAT())")[0]
	if got := NamedCollection(st); got != "" {
		t.Fatalf("nested header misidentified as collection: %q", got)
	}
	if got := SourceType(st); got != "HTTP" {
		t.Fatal(got)
	}
	st = Statements("CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(NAME 'my_conn' TABLE 't')) LIFETIME(0) LAYOUT(FLAT())")[0]
	if got := NamedCollection(st); got != "my_conn" {
		t.Fatalf("collection %q", got)
	}
}
