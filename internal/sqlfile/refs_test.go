package sqlfile

import (
	"reflect"
	"strings"
	"testing"
)

// refs renders the references of a scan as kind:name, in order.
func refs(s Scan) []string {
	out := make([]string, 0, len(s.Refs))
	for _, r := range s.Refs {
		n := r.Name
		if r.Database != "" {
			n = r.Database + "." + n
		}
		out = append(out, string(r.Kind)+":"+n)
	}

	return out
}

func TestScanRefs(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		want      []string
	}{
		{
			"view", "CREATE VIEW p.v AS SELECT a FROM p.t AS x LEFT JOIN `u` USING id WHERE b IN p.s AND c IN (1, 2)",
			[]string{"ref:p.t", "ref:u", "ref:p.s"},
		},
		{
			"in table as the server prints it", "CREATE VIEW p.v (`id` UInt64) AS SELECT id FROM p.t " +
				"WHERE (id IN (p.s)) AND (id GLOBAL IN (u)) AND (id NOT IN (1)) AND (id IN (a, b))",
			[]string{"ref:p.t", "ref:p.s", "ref:u"},
		},
		{
			"old style join and subquery", "CREATE VIEW v AS SELECT * FROM (SELECT * FROM a), b, (SELECT 1 FROM c) AS z",
			[]string{"ref:b", "ref:a", "ref:c"},
		}, // b by the FROM list, a and c by their own FROM
		{
			"cte", "CREATE VIEW v AS WITH w AS (SELECT * FROM t), 5 AS k SELECT * FROM w JOIN u ON 1",
			[]string{"ref:t", "ref:u"},
		},
		{
			"array join and from in calls", "CREATE VIEW v AS SELECT extract(DAY FROM d), trim(BOTH ' ' FROM s), " +
				"substring(s FROM 2) FROM t ARRAY JOIN arr LEFT ARRAY JOIN arr2",
			[]string{"ref:t"},
		},
		{
			"strings and comments", "CREATE VIEW v AS SELECT 'FROM x' /* FROM y */ FROM t -- JOIN z",
			[]string{"ref:t"},
		},
		{
			"mv", "CREATE MATERIALIZED VIEW p.mv TO p.dst (`a` UInt8) AS SELECT dictGet('p.d', 'x', id) AS a, " +
				"joinGet('j', 'v', id) FROM p.src",
			[]string{"to:p.dst", "dict:p.d", "join_get:j", "ref:p.src"},
		},
		{
			"rmv", "CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR DEPENDS ON a, p.b APPEND TO dst EMPTY AS SELECT * FROM src",
			[]string{"depends_on:a", "depends_on:p.b", "to:dst", "ref:src"},
		},
		{"ttl to volume", "CREATE TABLE t (d Date) ENGINE = MergeTree ORDER BY d TTL d TO VOLUME 'cold'", nil},
		{
			"dict calls", "CREATE VIEW v AS SELECT dictGetOrDefault('d1', 'x', k, 0), dictHas('p.d2', k), " +
				"dictIsIn('d3', a, b), joinGetOrNull('j', 'v', k) FROM dictionary('d4')",
			[]string{"dict:d1", "dict:p.d2", "dict:d3", "join_get:j", "dict:d4"},
		},
		{
			"default dictGet", "CREATE TABLE t (k UInt64, n String DEFAULT dictGet('d', 'n', k)) ENGINE = MergeTree ORDER BY k",
			[]string{"dict:d"},
		},
		{
			"buffer", "CREATE TABLE b (a UInt8) ENGINE = Buffer('p', 'dst', 1, 10, 100, 1, 2, 3, 4)",
			[]string{"engine:p.dst"},
		},
		{
			"buffer current database", "CREATE TABLE b (a UInt8) ENGINE = Buffer(currentDatabase(), dst, 1, 10, 100, 1, 2, 3, 4)",
			[]string{"engine:dst"},
		},
		{
			"distributed", "CREATE TABLE d (a UInt8) ENGINE = Distributed('{cluster}', 'p', 'local', rand())",
			[]string{"engine:p.local"},
		},
		{"dictionary engine", "CREATE TABLE d (a UInt8) ENGINE = Dictionary(p.dict)", []string{"dict:p.dict"}},
		{
			"dictionary source table", "CREATE DICTIONARY d (k UInt64, v String) PRIMARY KEY k " +
				"SOURCE(CLICKHOUSE(DB 'p' TABLE 'src' USER 'default')) LIFETIME(0) LAYOUT(FLAT())",
			[]string{"source:p.src"},
		},
		{
			"dictionary source query", "CREATE DICTIONARY d (k UInt64, v String) PRIMARY KEY k " +
				"SOURCE(CLICKHOUSE(QUERY 'SELECT k, v FROM p.src JOIN `u` USING k WHERE s = \\'x\\'')) " +
				"LIFETIME(0) LAYOUT(HASHED())",
			[]string{"source:p.src", "source:u"},
		},
		{
			"parameterised view call and table functions", "CREATE VIEW v AS SELECT a FROM pv(from = 1) " +
				"JOIN numbers(10) USING number JOIN view(SELECT x FROM t) USING x",
			[]string{"ref:pv", "ref:numbers", "ref:t"},
		},
		{
			"qualified parameterised view call as 25.8 prints it", "CREATE VIEW v AS SELECT k FROM `p.pv`(n = 10)",
			[]string{"ref:p.pv"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ScanRefs(tc.sql)
			if got := refs(s); !reflect.DeepEqual(got, tc.want) && len(got)+len(tc.want) > 0 {
				t.Errorf("refs\n got %q\nwant %q", got, tc.want)
			}
			if len(s.Refusals) > 0 {
				t.Errorf("refusals %+v", s.Refusals)
			}
		})
	}
}

func TestScanRefsFlags(t *testing.T) {
	s := ScanRefs("CREATE MATERIALIZED VIEW r REFRESH AFTER 1 SECOND TO dst EMPTY AS SELECT 1")
	if !s.Refresh || !s.Empty || s.Append {
		t.Errorf("refresh %v, empty %v, append %v", s.Refresh, s.Empty, s.Append)
	}
	if s = ScanRefs("CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR APPEND TO dst AS SELECT 'APPEND'"); !s.Append {
		t.Error("APPEND not seen")
	}
	if s = ScanRefs("CREATE MATERIALIZED VIEW m TO dst AS SELECT append FROM src"); s.Append {
		t.Error("APPEND of a view without REFRESH")
	}
	s = ScanRefs("CREATE MATERIALIZED VIEW m TO dst AS SELECT a AS refresh FROM src")
	if s.Refresh || s.Empty || s.Engine != "" {
		t.Errorf("plain MV: refresh %v, empty %v, engine %q", s.Refresh, s.Empty, s.Engine)
	}
	if e := ScanRefs("CREATE TABLE t (a UInt8) ENGINE = ReplicatedMergeTree('/p', 'r') ORDER BY a").Engine; e != "ReplicatedMergeTree" {
		t.Errorf("engine %q", e)
	}
}

func TestScanRefsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, sql, what string
	}{
		{"dictGet concat", "CREATE VIEW v AS SELECT dictGet(concat('d_', 'a'), 'x', k) FROM t", "dictGet() with a computed name"},
		{"dictHas database", "CREATE VIEW v AS SELECT\n  dictHas(currentDatabase() || '.d', k) FROM t", "dictHas() with a computed name"},
		{"joinGet identifier", "CREATE VIEW v AS SELECT joinGet(name, 'v', k) FROM t", "joinGet() with a computed name"},
		{"dictionary function", "CREATE VIEW v AS SELECT * FROM dictionary(concat('d', '1'))", "dictionary() with a computed name"},
		{"merge function", "CREATE VIEW v AS SELECT * FROM merge('p', '^t_')", "table function merge()"},
		{"merge engine", "CREATE TABLE m (a UInt8) ENGINE = Merge('p', '^t_')", "Merge engine"},
		{"remote", "CREATE VIEW v AS SELECT * FROM t JOIN remote('h', 'p', 'u') USING a", "table function remote()"},
		{"cluster", "CREATE VIEW v AS SELECT * FROM clusterAllReplicas('c', system.one)", "table function clusterAllReplicas()"},
		{
			"buffer computed", "CREATE TABLE b (a UInt8) ENGINE = Buffer(concat('p', ''), 'dst', 1, 1, 1, 1, 1, 1, 1)",
			"Buffer engine with a computed database or table",
		},
		{
			"in dictionary source query", "CREATE DICTIONARY d (k UInt64) PRIMARY KEY k " +
				"SOURCE(CLICKHOUSE(QUERY 'SELECT k FROM merge(\\'p\\', \\'^t\\')')) LIFETIME(0) LAYOUT(FLAT())",
			"table function merge()",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := ScanRefs(tc.sql)
			if len(s.Refusals) != 1 || !strings.HasPrefix(s.Refusals[0].What, tc.what) {
				t.Fatalf("refusals %+v, want %q", s.Refusals, tc.what)
			}
			if want := strings.Count(tc.sql, "\n") + 1; s.Refusals[0].Line != want {
				t.Errorf("line %d, want %d", s.Refusals[0].Line, want)
			}
		})
	}
}

// The target after TO of a materialized view, refreshable or not, quoted or not.
func TestScanRefsTo(t *testing.T) {
	for ddl, want := range map[string]string{
		"CREATE MATERIALIZED VIEW probe.mv TO probe.t2\n(\n    `id` UInt64\n)\nAS SELECT id\nFROM probe.k": "t2",
		"CREATE MATERIALIZED VIEW probe.rmv\nREFRESH EVERY 1 HOUR APPEND TO probe.t1\n(\n    `id` UInt64\n)\n" +
			"DEFINER = default SQL SECURITY DEFINER\nAS SELECT id\nFROM probe.t2": "t1",
		"CREATE MATERIALIZED VIEW probe.x TO probe.`a b` (`id` UInt64) AS SELECT 1":                       "a b",
		"CREATE MATERIALIZED VIEW `p``q`.x REFRESH EVERY 1 HOUR TO `p``q`.t (`id` UInt64) AS SELECT 1":    "t",
		"CREATE MATERIALIZED VIEW probe.x (`id` UInt64) ENGINE = MergeTree ORDER BY id AS SELECT 1 TO":    "",
		"CREATE MATERIALIZED VIEW probe.x REFRESH EVERY 1 HOUR (`id` UInt64) ENGINE = Memory AS SELECT 1": "",
	} {
		got := ""
		for _, r := range ScanRefs(ddl).Refs {
			if r.Kind == RefTo {
				got = r.Name
			}
		}
		if got != want {
			t.Errorf("TO of %q = %q, want %q", ddl, got, want)
		}
	}
}
