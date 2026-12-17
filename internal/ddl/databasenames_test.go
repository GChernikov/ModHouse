package ddl

import (
	"strings"
	"testing"
)

// TestTablePosition: an alias equal to the name of the database leaves a qualifier alone
// only where the name may be a column.
func TestTablePosition(t *testing.T) {
	objects := map[string]bool{"t": true, "ids": true, "j": true}
	for q, want := range map[string]string{
		"SELECT count() AS x FROM t WHERE id IN (x.ids)":   "",
		"SELECT count() AS x FROM t WHERE id IN x.ids":     "",
		"SELECT 1 AS x FROM x.t AS a, x.ids, x.j AS b":     "SELECT 1 AS x FROM t AS a, ids, j AS b",
		"SELECT 1 AS x FROM (SELECT 1 FROM a) AS a, x.ids": "SELECT 1 AS x FROM (SELECT 1 FROM a) AS a, ids",
		"SELECT 1 AS x, joinGet(x.j, 'v', 1)":              "SELECT 1 AS x, joinGet(j, 'v', 1)",
		// a column: after 25.5 the right side of IN takes one
		"SELECT 1 FROM a AS x WHERE 5 IN (x.ids)":                 "",
		"SELECT 1 FROM db.a AS x WHERE 5 IN x.ids":                "",
		"SELECT 1 FROM a x WHERE 5 IN (x.ids)":                    "",
		"SELECT 1 FROM b, a AS x WHERE 5 IN (x.ids)":              "",
		"SELECT 1 FROM (SELECT 1) AS x WHERE 5 IN (x.ids)":        "",
		"SELECT 1 FROM f(1) AS x WHERE 5 IN (x.ids)":              "",
		"WITH x AS (SELECT 1) SELECT 1 FROM x WHERE 5 IN (x.ids)": "",
		"SELECT x.ids, f(x.ids), 1 IN (x.ids, 2) FROM t AS x":     "",
		"SELECT 1 FROM t AS x ARRAY JOIN a, x.ids":                "",
		"SELECT 1 FROM t AS x ARRAY JOIN x.ids":                   "",
		"SELECT 1 FROM t AS x ORDER BY a, x.ids":                  "",
		// another server: the name does not say which database
		"SELECT id FROM cluster('c', 'x.t')":                       "",
		"SELECT id FROM cluster('c', x.t)":                         "",
		"SELECT id FROM cluster('c', 'x', 't')":                    "",
		"SELECT id FROM clusterAllReplicas('c', view(SELECT x.t))": "",
	} {
		if want == "" {
			want = q
		}
		if got, _ := Normalise(q, "x", objects); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	const view = "CREATE VIEW x.v AS SELECT 1 FROM cluster('c', 'x.t') AS a, cluster('c', x.t) AS b, " +
		"cluster('c', view(SELECT 1 FROM x.t)) AS d"
	if got := Transform(view, TransformOptions{DB: "x", Objects: objects, Name: "v", DatabaseVar: "V"}); got !=
		strings.Replace(view, "CREATE VIEW x.v", "CREATE OR REPLACE VIEW v", 1)+";\n" {
		t.Errorf("got  %s", got)
	}
	for _, q := range []string{
		"SELECT 1 FROM cluster('c', 'x.t')", "SELECT 1 FROM cluster('c', view(SELECT 1 FROM x.t))",
		"SELECT 1 FROM cluster('c', merge('x', '^t'))",
		"SOURCE(CLICKHOUSE(QUERY 'SELECT 1 FROM cluster(\\'c\\', x, t)'))",
		"SOURCE(CLICKHOUSE(QUERY 'SELECT 1 FROM cluster(\\'c\\', x.t)'))",
	} {
		if CheckByHand(q, "x") == "" {
			t.Errorf("not to check by hand: %s", q)
		}
	}
	// remote() is another server: the database of it is this one in a scratch database and
	// for a comparison.
	for _, values := range []bool{false, true} {
		got := ownNames("SELECT id FROM remote('h', 'x.t', 'u')", ownDatabase{db: "x", objects: objects, values: values})
		if want := "SELECT id FROM remote('h', 't', 'u')"; got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	// No alias is meant there, and the variable stands for any name.
	const aliased = "SELECT 1 AS x FROM cluster('c', x.t)"
	if got := ownNames(aliased, ownDatabase{db: "x", objects: objects}); got != "SELECT 1 AS x FROM cluster('c', t)" {
		t.Errorf("got  %s", got)
	}
	if got := ownNames(aliased, ownDatabase{db: "x", objects: objects, keep: "${V}"}); got !=
		"SELECT 1 AS x FROM cluster('c', `${V}`.t)" {
		t.Errorf("got  %s", got)
	}
	// a table called cluster
	if got, _ := Normalise("CREATE TABLE x.cluster (n String DEFAULT dictGet('x.t', 'n', 1))", "x",
		map[string]bool{"t": true, "cluster": true}); got != "CREATE TABLE cluster (n String DEFAULT dictGet('t', 'n', 1))" {
		t.Errorf("got  %s", got)
	}
}

func TestBareCreate(t *testing.T) {
	for ddl, want := range map[string]string{
		"-- a\nCREATE OR REPLACE VIEW v ON CLUSTER '{c}' AS SELECT 1;\n":    "CREATE VIEW v AS SELECT 1",
		"CREATE TABLE IF NOT EXISTS `v` ON CLUSTER c (id UInt64)":           "CREATE TABLE `v` (id UInt64)",
		"CREATE MATERIALIZED VIEW IF NOT EXISTS v TO t AS SELECT ';'; -- b": "CREATE MATERIALIZED VIEW v TO t AS SELECT ';'",
	} {
		if got, ok := BareCreate(ddl, "v"); !ok || got != want {
			t.Errorf("%v\ngot  %q\nwant %q", ok, got, want)
		}
	}
	if got, ok := BareCreate("INSERT INTO v VALUES (1)", "v"); ok {
		t.Errorf("got %q", got)
	}
}

// TestInTable: for a comparison db.t after IN is the table, unless a table has the alias db.
func TestInTable(t *testing.T) {
	own := ownDatabase{db: "x", objects: map[string]bool{"t": true, "ids": true}}
	for q, want := range map[string]string{
		"SELECT count() AS x FROM t WHERE id IN (x.ids)": "SELECT count() AS x FROM t WHERE id IN (ids)",
		"SELECT count() AS x FROM t WHERE id IN x.ids":   "SELECT count() AS x FROM t WHERE id IN ids",
		"SELECT b, a AS x FROM t WHERE id IN (x.ids)":    "SELECT b, a AS x FROM t WHERE id IN (ids)",
		// columns
		"SELECT 1 FROM a AS x WHERE 5 IN (x.ids)":                       "",
		"SELECT 1 FROM db.a AS x WHERE 5 IN x.ids":                      "",
		"SELECT 1 FROM a x WHERE 5 IN (x.ids)":                          "",
		"SELECT 1 FROM b, a AS x WHERE 5 IN (x.ids)":                    "",
		"SELECT 1 FROM (SELECT 1) AS x WHERE 5 IN (x.ids)":              "",
		"SELECT 1 FROM f(1) AS x WHERE 5 IN (x.ids)":                    "",
		"SELECT 1 FROM t ARRAY JOIN tags, nest AS x WHERE 5 IN (x.ids)": "",
		"WITH x AS (SELECT 1) SELECT 1 FROM x WHERE 5 IN (x.ids)":       "",
		"SELECT 1 AS x FROM t WHERE 1 IN (x.ids, 2)":                    "",
	} {
		if want == "" {
			want = q
		}
		if got := ownNames(q, own); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// TestCheckByHand: SQL a dump writes no variable into is told whatever the database there
// is called, the name of the dumped one wherever it still stands, until there is a variable.
func TestCheckByHand(t *testing.T) {
	const (
		dict    = "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE("
		foreign = "reads another server"
		named   = "still has the name"
	)
	for ddl, want := range map[string]string{
		"CREATE VIEW v AS SELECT 1 FROM remote('h', 'x', 't')":                  foreign,
		"CREATE VIEW v AS SELECT 1 FROM remote('h', 'y.t')":                     foreign,
		"CREATE VIEW v AS SELECT 1 FROM remote('h', `x.t`)":                     foreign,
		"CREATE VIEW v AS SELECT 1 FROM cluster('c', `x.t`)":                    foreign,
		"CREATE VIEW v AS SELECT 1 FROM cluster('c', merge('x', '^t'))":         foreign,
		"CREATE VIEW v AS SELECT 1 FROM remote('h', 'y', 't', 'u', '${PW}')":    foreign,
		dict + "CLICKHOUSE(HOST 'h' QUERY 'SELECT 1 FROM analytics.t'))":        foreign,
		dict + "CLICKHOUSE(QUERY 'SELECT 1 FROM remote(\\'h\\', y.t)'))":        foreign,
		"CREATE VIEW v AS SELECT 1 FROM remote('h', '${X}', 't')":               "",
		"CREATE VIEW v AS SELECT 1 FROM cluster('c', '${m.cluster.c.x}.t')":     "",
		dict + "CLICKHOUSE(HOST 'h' QUERY 'SELECT 1 FROM ${X}.t'))":             "",
		"CREATE TABLE a (x UInt8, INDEX cluster (x, y) TYPE minmax)":            "",
		"CREATE VIEW v AS SELECT 'x' AS a":                                      named,
		"CREATE VIEW v AS SELECT '/x/' AS a":                                    named,
		"CREATE VIEW v AS SELECT '/x_old/' AS a":                                "",
		"CREATE VIEW v AS SELECT x.id FROM t AS x":                              named,
		dict + "CLICKHOUSE(QUERY 'SELECT id FROM t WHERE database = \\'x\\''))": named,
		dict + "CLICKHOUSE(HOST 'h' DB 'x' TABLE 't'))":                         named,
		dict + "CLICKHOUSE(DB '${x}' TABLE 't'))":                               "",
		"CREATE VIEW v AS SELECT x FROM t WHERE xy = 'y'":                       "",
	} {
		if got := CheckByHand(ddl, "x"); (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", ddl, got, want)
		}
	}
}

func TestOtherDatabases(t *testing.T) {
	const q = "CREATE VIEW v AS SELECT b.id FROM y.t AS b, z.t JOIN `${CH_DB}`.t JOIN x.t JOIN system.one"
	if got := strings.Join(OtherDatabases(q, "x"), " "); got != "y z" {
		t.Errorf("got %s", got)
	}
	for q, want := range map[string]string{
		"SELECT dictGet('y.d', 'n', id), dictGet('d.e', 'n', 1), joinGet('x.j', 'v', 1) FROM t": "y d",
		"CREATE TABLE m (a UInt8) ENGINE = Merge('y', '^t')":                                    "y",
		"CREATE TABLE b (a UInt8) ENGINE = Buffer('x', 't', 1)":                                 "",
		"SELECT 'y.t', f('y.t') FROM merge('y', '^t')":                                          "y",
	} {
		if got := strings.Join(OtherDatabases(q, "x"), " "); got != want {
			t.Errorf("%s: got %s", q, got)
		}
	}
	const dict = "CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(QUERY 'SELECT 1 FROM y.t'))"
	if got := strings.Join(OtherDatabases(dict, "x"), " "); got != "y" {
		t.Errorf("got %s", got)
	}
}

func TestQuotedAs(t *testing.T) {
	got := QuotedAs("SELECT `id`, `a-b` FROM cluster('c', `x`.t)", "SELECT `id`, `a-b` FROM cluster('c', x.t)")
	if want := "SELECT `id`, `a-b` FROM cluster('c', x.t)"; got != want {
		t.Errorf("got %s", got)
	}
}

func TestShowsSecret(t *testing.T) {
	const shown = "SELECT 'a' FROM remote('h', 'd', 't', 'u', '[HIDDEN]')"
	for entry, want := range map[string]bool{
		"SELECT 'a' FROM remote('h', 'd', 't', 'u', 'pw')":       true,
		"SELECT 'a' FROM remote('h', 'd', 't', 'u', '${PW}')":    false,
		"SELECT 'a' FROM remote('h', 'd', 't', 'u', '[HIDDEN]')": false,
	} {
		if ShowsSecret(entry, shown) != want {
			t.Error(entry)
		}
	}
}

func TestWithKeeperArgs(t *testing.T) {
	const head = "CREATE TABLE t (a UInt8) ENGINE = "
	for in, want := range map[string]string{
		"ReplicatedMergeTree ORDER BY a":             "ReplicatedMergeTree('<path>', '<replica>') ORDER BY a",
		"ReplicatedMergeTree() ORDER BY a":           "ReplicatedMergeTree('<path>', '<replica>') ORDER BY a",
		"ReplicatedReplacingMergeTree(v) ORDER BY a": "ReplicatedReplacingMergeTree('<path>', '<replica>', v) ORDER BY a",
		"ReplicatedMergeTree('p', 'r') ORDER BY a":   "ReplicatedMergeTree('p', 'r') ORDER BY a",
		"MergeTree ORDER BY a":                       "MergeTree ORDER BY a",
	} {
		if got := WithKeeperArgs(head + in); got != head+want {
			t.Errorf("got  %s\nwant %s", got, head+want)
		}
	}
}
