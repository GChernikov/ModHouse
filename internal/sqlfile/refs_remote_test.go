package sqlfile

import (
	"reflect"
	"testing"
)

// What a CLICKHOUSE source with a HOST that is no loopback names is a remote reference, the
// server's to confirm.
func TestScanRefsRemoteSource(t *testing.T) {
	cases := map[string][]string{
		"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'ch-a.internal' PORT 9000 " +
			"DB 'ref' TABLE 'countries')) LIFETIME(0) LAYOUT(FLAT())": {"remote source:ref.countries"},
		"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'ch-a' QUERY " +
			"'SELECT id FROM ref.countries')) LIFETIME(0) LAYOUT(FLAT())": {"remote source:ref.countries"},
		"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST 'localhost' DB 'ref' " +
			"TABLE 'countries')) LIFETIME(0) LAYOUT(FLAT())": {"source:ref.countries"},
		"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'ref' TABLE 'countries')) " +
			"LIFETIME(0) LAYOUT(FLAT())": {"source:ref.countries"},
		// unknown before the variable has its value
		"CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(HOST '${CH_HOST}' DB 'ref' TABLE " +
			"'countries')) LIFETIME(0) LAYOUT(FLAT())": {"source:ref.countries"},
	}
	for sql, want := range cases {
		scan := ScanRefs(sql)
		got := refs(scan)
		for i, r := range scan.Refs {
			if r.Remote {
				got[i] = "remote " + got[i]
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", sql, got, want)
		}
	}
	for source, want := range map[string]*RemoteSource{
		"HOST 'ch-a' DB 'ref' TABLE 'c'": {DB: "ref", Table: "c"}, "DB 'ref' TABLE 'c'": nil,
		"HOST '::1' DB 'ref' TABLE 'c'": nil, "HOST 'ch-a' QUERY 'SELECT 1'": {Query: "SELECT 1"},
	} {
		sql := "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" + source + ")) LAYOUT(FLAT())"
		if got := RemoteSourceOf(sql); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the source of another server is %+v, want %+v", source, got, want)
		}
	}
}

func TestRemoteCalls(t *testing.T) {
	sql := "SELECT n FROM remote('ch-a:9000', 'db', 't') JOIN remote('localhost:9000', 'db', 't') " +
		"JOIN remoteSecure('ch-b', db.t) JOIN cluster('c', db.t) JOIN remote('${HOST}', 'db', 't') WHERE remote = 1"
	want := []string{"remote('ch-a:9000', 'db', 't')", "remoteSecure('ch-b', db.t)"}
	if got := RemoteCalls(sql); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	for text, want := range map[string]bool{
		"remote('a', 'db', 't')": true, "remoteSecure('a', db.t)": true, "SELECT n FROM `db.t`": true,
		"SELECT db FROM other.db": false, "remote('db-a', 'other', 't')": false,
	} {
		if got := NamesDatabase(text, "db"); got != want {
			t.Errorf("%s names the database: %v, want %v", text, got, want)
		}
	}
}
