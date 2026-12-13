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
	for source, want := range map[string]string{
		"HOST 'ch-a' DB 'ref' TABLE 'c'": "ref", "DB 'ref' TABLE 'c'": "", "HOST '::1' DB 'ref' TABLE 'c'": "",
		"HOST 'ch-a' TABLE 'c'": "",
	} {
		sql := "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" + source + ")) LAYOUT(FLAT())"
		if got := RemoteDatabase(sql); got != want {
			t.Errorf("%s: the database of another server is %q, want %q", source, got, want)
		}
	}
}
