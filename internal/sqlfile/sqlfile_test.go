package sqlfile

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/envsub"
)

func TestLexSkipsCommentsAndLiterals(t *testing.T) {
	src := "SELECT 'a;b''c', `x``y`, \"q\" -- CREATE TABLE no\n" +
		"/* outer /* nested */ still; */ # comment\n$$ heredoc; $$ $t$ x $t$ 1.5e3;"
	toks := Lex(src)
	kinds := make([]Kind, 0, len(toks))
	values := make([]string, 0, len(toks))
	for _, tok := range toks {
		kinds = append(kinds, tok.Kind)
		values = append(values, tok.Value)
	}
	wantKinds := []Kind{Word, String, Punct, Ident, Punct, Ident, Comment, Comment, Comment, String, String, Number, Punct}
	if !reflect.DeepEqual(kinds, wantKinds) {
		t.Fatalf("kinds:\n got %v\nwant %v\nvalues %q", kinds, wantKinds, values)
	}
	if values[3] != "x`y" || values[5] != "q" {
		t.Fatalf("unquoted identifiers: %q", values)
	}
}

func TestLexLines(t *testing.T) {
	toks := Lex("a\n/* x\ny */ b\n'multi\nline' c")
	got := make([]int, 0, len(toks))
	for _, tok := range toks {
		got = append(got, tok.Line)
	}
	if want := []int{1, 2, 3, 4, 5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("lines: got %v, want %v", got, want)
	}
}

func TestStatementsSections(t *testing.T) {
	src := `-- +goose Up
CREATE TABLE a (x UInt8) ENGINE = Memory;
-- +goose StatementBegin
SELECT 1; SELECT 2;
-- +goose StatementEnd
-- +goose Down
DROP TABLE a`
	stmts := Statements(src)
	if len(stmts) != 3 {
		t.Fatalf("got %d statements: %+v", len(stmts), stmts)
	}
	if stmts[0].Line != 2 || stmts[0].Section != Up || stmts[0].Keyword(0) != "CREATE" {
		t.Fatalf("stmt 0: %+v", stmts[0])
	}
	if got := stmts[1].Text(); got != "SELECT 1 ; SELECT 2" {
		t.Fatalf("block: %q", got)
	}
	if stmts[2].Section != Down || stmts[2].Line != 7 {
		t.Fatalf("stmt 2: %+v", stmts[2])
	}
}

func TestParseCreate(t *testing.T) {
	tests := []struct {
		sql  string
		want Create
		ok   bool
	}{
		{
			sql:  "CREATE TABLE IF NOT EXISTS t ON CLUSTER '{cluster}' (x UInt8) ENGINE = MergeTree ORDER BY x",
			want: Create{Kind: Table, Name: "t", IfNotExists: true, OnCluster: true, Line: 1},
			ok:   true,
		},
		{
			sql:  "create or replace view `db`.`v` as select 1",
			want: Create{Kind: View, Database: "db", Name: "v", OrReplace: true, Line: 1},
			ok:   true,
		},
		{
			sql:  "CREATE MATERIALIZED VIEW mv TO t AS SELECT a FROM x JOIN y ON cluster = 1",
			want: Create{Kind: MaterializedView, Name: "mv", Line: 1},
			ok:   true,
		},
		{
			sql:  "CREATE DICTIONARY IF NOT EXISTS d ON CLUSTER c (k UInt64) PRIMARY KEY k",
			want: Create{Kind: Dictionary, Name: "d", IfNotExists: true, OnCluster: true, Line: 1},
			ok:   true,
		},
		{
			// The database variable of the project, unexpanded (a migration of a schema
			// taken over).
			sql:  "CREATE DICTIONARY ${CH_DB}.d (k UInt64) PRIMARY KEY k",
			want: Create{Kind: Dictionary, Database: "${CH_DB}", Name: "d", Line: 1},
			ok:   true,
		},
		{sql: "CREATE TABLE ${CH_DB} (k UInt64)"},
		{sql: "CREATE FUNCTION f AS (x) -> x"},
		{sql: "CREATE MATERIALIZED x"},
		{sql: "SELECT 1"},
	}
	for _, tt := range tests {
		stmts := Statements(tt.sql)
		got, ok := ParseCreate(stmts[0])
		got.Off, got.End, got.At = 0, 0, 0 // TestTransform covers them
		if ok != tt.ok || got != tt.want {
			t.Errorf("%q:\n got %+v %v\nwant %+v %v", tt.sql, got, ok, tt.want, tt.ok)
		}
	}
}

func TestParseCreateOfPlaceholderDatabase(t *testing.T) {
	src := "CREATE TABLE IF NOT EXISTS ${CH_DB}.t (k UInt64) ENGINE = Memory"
	c, ok := ParseCreateOf(Statements(src)[0], "t")
	if !ok || c.Database != "${CH_DB}" || src[c.Off:c.End] != "${CH_DB}.t" {
		t.Fatalf("got %+v %v", c, ok)
	}
	if a, ok := ParseAlter(Statements("ALTER TABLE ${CH_DB}.t ADD COLUMN v String")[0]); !ok || a.Name != "t" {
		t.Fatalf("alter: %+v %v", a, ok)
	}
}

func TestParseDrop(t *testing.T) {
	d, ok := ParseDrop(Statements("DROP TABLE IF EXISTS mv ON CLUSTER c SYNC")[0])
	if !ok || d.Kind != "TABLE" || d.Name != "mv" || !d.IfExists {
		t.Fatalf("got %+v %v", d, ok)
	}
	d, ok = ParseDrop(Statements("drop view v")[0])
	if !ok || d.Kind != "VIEW" || d.IfExists {
		t.Fatalf("got %+v %v", d, ok)
	}
	if _, ok := ParseDrop(Statements("DROP DATABASE x")[0]); ok {
		t.Fatal("DROP DATABASE recognized")
	}
}

func TestParseAlter(t *testing.T) {
	sql := `ALTER TABLE t ON CLUSTER '{cluster}'
    ADD COLUMN IF NOT EXISTS a Nullable(String) DEFAULT NULL AFTER b,
    DROP COLUMN c,
    ADD INDEX idx (x, y) TYPE minmax,
    DROP PROJECTION IF EXISTS p,
    MODIFY COLUMN d String,
    MATERIALIZE INDEX ` + "`idx`" + ` IN PARTITION 1,
    MATERIALIZE COLUMN d
    SETTINGS mutations_sync = 2`
	a, ok := ParseAlter(Statements(sql)[0])
	if !ok || a.Name != "t" {
		t.Fatalf("got %+v %v", a, ok)
	}
	want := []AlterAction{
		{Verb: "ADD", Target: "COLUMN", Name: "a", Guarded: true, Line: 2},
		{Verb: "DROP", Target: "COLUMN", Name: "c", Line: 3},
		{Verb: "ADD", Target: "INDEX", Name: "idx", Line: 4},
		{Verb: "DROP", Target: "PROJECTION", Name: "p", Guarded: true, Line: 5},
		{Verb: "MATERIALIZE", Target: "INDEX", Name: "idx", Line: 7},
	}
	if !reflect.DeepEqual(a.Actions, want) {
		t.Fatalf("actions:\n got %+v\nwant %+v", a.Actions, want)
	}

	a, ok = ParseAlter(Statements("ALTER TABLE IF EXISTS db.t ADD COLUMN v String")[0])
	if !ok || a.Name != "t" || len(a.Actions) != 1 {
		t.Fatalf("IF EXISTS: %+v %v", a, ok)
	}
}

func TestHasOnCluster(t *testing.T) {
	for sql, want := range map[string]bool{
		"RENAME TABLE a TO b ON CLUSTER c":                                                               true,
		"ALTER TABLE t ON CLUSTER c DROP COLUMN x":                                                       true,
		"CREATE VIEW v AS SELECT x FROM a JOIN b ON cluster = 1":                                         false,
		"CREATE TABLE t (on_cluster UInt8) ENGINE = Memory":                                              false,
		"-- ON CLUSTER\nCREATE TABLE t (x UInt8) ENGINE = Memory":                                        false,
		"SYSTEM SYNC REPLICA ON CLUSTER c t":                                                             true,
		"GRANT ON CLUSTER `c` SELECT ON db.t TO u":                                                       true,
		"CREATE TABLE t ON CLUSTER '{cluster}' AS other":                                                 true,
		"CREATE FUNCTION f ON CLUSTER c AS (x) -> x":                                                     true,
		"DELETE FROM t ON CLUSTER c WHERE a = 1":                                                         true,
		"CREATE TABLE t (a UInt8) ENGINE = Memory AS SELECT 1 FROM x JOIN y ON cluster c":                false,
		"ALTER TABLE t DELETE WHERE id IN (SELECT 1 ON CLUSTER c)":                                       false,
		"CREATE DICTIONARY d (k UInt64) PRIMARY KEY k SOURCE(CLICKHOUSE(QUERY 'SELECT 1 ON CLUSTER c'))": false,
	} {
		if got := HasOnCluster(Statements(sql)[0]); got != want {
			t.Errorf("%q: got %v, want %v", sql, got, want)
		}
	}
}

func TestPrepare(t *testing.T) {
	vars := envsub.MapLookup(map[string]string{"BROKERS": "k:9092"})

	src := "-- +goose ENVSUB ON\nCREATE TABLE t (x String DEFAULT '${BROKERS}') ENGINE = Memory -- c\n"
	got, err := Prepare(src, vars)
	if err != nil {
		t.Fatal(err)
	}
	want := "-- +goose ENVSUB ON\nCREATE TABLE t (x String DEFAULT 'k:9092') ENGINE = Memory -- c\n"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}

	_, err = Prepare("x\n${MISSING}", vars)
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("error: %v", err)
	}

	_, err = Prepare("SELECT 1;\n-- SET in a comment\nset max_threads = 1", vars)
	if !errors.Is(err, ErrSet) || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("SET: %v", err)
	}
}

func TestMacroStrings(t *testing.T) {
	s := Statements("CREATE TABLE t ON CLUSTER '{cluster}' (x UInt8 DEFAULT '{nope}') " +
		"ENGINE = ReplicatedMergeTree('/t/{shard}/x', '{replica}') ORDER BY x SETTINGS a = '{nope}'")[0]
	got := MacroStrings(s)
	want := []string{"{cluster}", "/t/{shard}/x", "{replica}"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := MacroStrings(Statements("CREATE TABLE d ENGINE Distributed('{c}', db, t)")[0]); len(got) != 1 || got[0] != "{c}" {
		t.Fatalf("Distributed: %q", got)
	}
	if got := MacroStrings(Statements("CREATE VIEW v AS SELECT x FROM a JOIN b ON cluster = 1")[0]); len(got) != 0 {
		t.Fatalf("a join on a column named cluster: %q", got)
	}
}

func TestReplicatedArgs(t *testing.T) {
	for src, want := range map[string]string{
		"CREATE TABLE t (x UInt8) ENGINE = ReplicatedMergeTree ORDER BY x":                                     "",
		"CREATE TABLE t (x UInt8) ENGINE = ReplicatedMergeTree() ORDER BY x":                                   "",
		"CREATE TABLE t (x UInt8, v UInt8) ENGINE ReplicatedReplacingMergeTree(v) ORDER BY x":                  "",
		"CREATE TABLE t (x UInt8) ENGINE = ReplicatedMergeTree(\n'/t/{uuid}' /* p */, '{replica}') ORDER BY x": "'/t/{uuid}', '{replica}'",
	} {
		got, ok := ReplicatedArgs(Statements(src)[0])
		if !ok || got != want {
			t.Errorf("%s: %q %v, want %q", src, got, ok, want)
		}
	}
	for _, src := range []string{
		"CREATE TABLE t (x UInt8) ENGINE = MergeTree ORDER BY x",
		"CREATE VIEW v AS SELECT 'ReplicatedMergeTree' AS e",
		"CREATE TABLE t (x UInt8) ENGINE = ReplicatedMergeTree('/t/' || 'x', '{replica}') ORDER BY x",
		"CREATE TABLE t (x UInt8) ENGINE = ReplicatedMergeTree('/t/x', '{replica}' || '') ORDER BY x",
	} {
		if got, ok := ReplicatedArgs(Statements(src)[0]); ok {
			t.Errorf("%s: %q", src, got)
		}
	}
}

func TestParseInsert(t *testing.T) {
	for src, want := range map[string]Insert{
		"INSERT INTO t VALUES (1)":            {Name: "t"},
		"INSERT INTO TABLE db.`t x` SELECT 1": {Database: "db", Name: "t x"},
		"insert into t (a) format Values (1)": {Name: "t"},
	} {
		got, ok := ParseInsert(Statements(src)[0])
		if !ok || got != want {
			t.Fatalf("%s: %+v %v", src, got, ok)
		}
	}
	if _, ok := ParseInsert(Statements("INSERT INTO FUNCTION s3('x') SELECT 1")[0]); ok {
		t.Fatal("table function")
	}
}

func TestHasDown(t *testing.T) {
	if HasDown("-- +goose Up\nSELECT 1;\n-- +goose Down\n") {
		t.Fatal("empty Down counted")
	}
	if !HasDown("SELECT 1;\n-- +goose Down\nSELECT 2;") {
		t.Fatal("Down not found")
	}
}

func TestChecksum(t *testing.T) {
	if got := Checksum([]byte("")); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatal(got)
	}
}

func TestSourceAndWrites(t *testing.T) {
	for _, tc := range []struct {
		sql, kind, engine string
		writes            bool
	}{
		{"CREATE TABLE IF NOT EXISTS t ON CLUSTER c (a UInt8) ENGINE = ReplicatedMergeTree ORDER BY a", "table", "ReplicatedMergeTree", false},
		{"CREATE TABLE t ENGINE = Memory AS SELECT 1 AS a", "table", "Memory", true},
		{"CREATE TABLE t (a UInt8) ENGINE = Memory AS other", "table", "Memory", false},
		{"CREATE OR REPLACE VIEW v AS SELECT (SELECT 1) AS refresh", "view", "View", false},
		{"CREATE MATERIALIZED VIEW m TO t AS SELECT a FROM s", "mv", "MaterializedView", false},
		{"CREATE MATERIALIZED VIEW m ENGINE = Memory POPULATE AS SELECT a FROM s", "mv", "MaterializedView", true},
		{"CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO t AS SELECT 1 AS a", "rmv", "MaterializedView", true},
		{"CREATE DICTIONARY d (k UInt64) PRIMARY KEY k SOURCE(NULL()) LAYOUT(FLAT()) LIFETIME(0)", "dict", "Dictionary", false},
	} {
		st := Statements(tc.sql)[0]
		c, ok := ParseCreate(st)
		if !ok {
			t.Fatalf("%q: not a CREATE", tc.sql)
		}
		if kind, engine := Source(c, tc.sql); kind != tc.kind || engine != tc.engine {
			t.Errorf("%q: %s %s, want %s %s", tc.sql, kind, engine, tc.kind, tc.engine)
		}
	}
}

func TestParseCreateOf(t *testing.T) {
	for _, tc := range []struct {
		sql, name, words string
		ok, ifNotExists  bool
	}{
		{"CREATE WINDOW VIEW wv TO dst AS SELECT count() FROM src GROUP BY tumble(t, INTERVAL 1 SECOND)", "wv", "WINDOW VIEW", true, false},
		{"CREATE LIVE VIEW IF NOT EXISTS db.lv WITH REFRESH 5 AS SELECT 1", "lv", "LIVE VIEW", true, true},
		{"create masking policy `p` ON CLUSTER c ON t", "p", "MASKING POLICY", true, false},
		{"CREATE VIEW view AS SELECT 1", "view", "", true, false}, // a modeled kind: ParseCreate
		{"CREATE WINDOW VIEW other TO dst AS SELECT 1", "wv", "", false, false},
		{"CREATE wv AS SELECT 1", "wv", "", false, false}, // no kind words
		{"CREATE WINDOW VIEW IF NOT EXISTS other AS SELECT 1", "wv", "", false, false},
	} {
		c, ok := ParseCreateOf(Statements(tc.sql)[0], tc.name)
		if ok != tc.ok || ok && (c.Words != tc.words || c.Name != tc.name || c.IfNotExists != tc.ifNotExists) {
			t.Errorf("%s: %+v %v", tc.sql, c, ok)
		}
	}
	c, _ := ParseCreateOf(Statements("CREATE WINDOW VIEW wv ON CLUSTER '{cluster}' TO dst AS SELECT 1")[0], "wv")
	if c.Kind != Other || !c.OnCluster {
		t.Errorf("%+v", c)
	}
}

// TestHistory follows objects through CREATE, DROP (also of several names), RENAME,
// EXCHANGE, ALTER, REPLACE TABLE, DETACH and ATTACH in the order the scripts ran, and
// records the names dropped or renamed away.
// Dictionaries are renamed and exchanged like tables.
func TestHistoryDictionaries(t *testing.T) {
	const d = " (k UInt64) PRIMARY KEY k SOURCE(NULL()) LAYOUT(FLAT()) LIFETIME(0);\n"
	trace := history([]Script{{Path: "m.sql", Raw: "CREATE DICTIONARY d_tmp" + d +
		"RENAME DICTIONARY d_tmp TO d;\nCREATE DICTIONARY e1" + d + "CREATE DICTIONARY e2" + d +
		"EXCHANGE DICTIONARIES e1 AND e2;\nDROP DICTIONARY e2;\n"}})
	if got := traceNames(trace, false); !slices.Equal(got, []string{"d", "e1"}) {
		t.Errorf("objects %v", got)
	}
	if got := traceNames(trace, true); !slices.Equal(got, []string{"d_tmp", "e2"}) {
		t.Errorf("gone %v", got)
	}
	if line := trace["e1"].Definition.Statement.Line; line != 4 {
		t.Errorf("e1 after the exchange is defined on line %d, want 4 (CREATE DICTIONARY e2)", line)
	}
}

func TestHistory(t *testing.T) {
	scripts := []Script{
		{Path: "schema/a.sql", Schema: true, Raw: "CREATE TABLE IF NOT EXISTS a (x UInt8) ENGINE = Memory"},
		{Path: "schema/k.sql", Schema: true, Raw: "CREATE TABLE IF NOT EXISTS k (x UInt8) ENGINE = Kafka " +
			"SETTINGS kafka_broker_list = '${B}'"},
		{Path: "m1.sql", Raw: "-- +goose Up\n" +
			"CREATE TABLE IF NOT EXISTS a (x UInt16) ENGINE = Memory;\n" + // a exists: skipped
			"ALTER TABLE k DELETE WHERE 1;\n" + // a mutation: the definition stays
			"CREATE TABLE b_tmp (x UInt8) ENGINE = Memory;\n" +
			"RENAME TABLE b_tmp TO b;\n" +
			"CREATE TABLE c AS a;\n" +
			"ALTER TABLE IF EXISTS a ON CLUSTER x MODIFY SETTING s = ${S}, DROP PARTITION 1;\n" +
			"CREATE TABLE d1 (x UInt8) ENGINE = Memory;\nCREATE TABLE d2 (x UInt8) ENGINE = Memory;\n" +
			"EXCHANGE TABLES d1 AND d2;\nDROP TABLE d2;\n" +
			"-- +goose Down\nDROP TABLE b;\n"},
		{Path: "schema/r.sql", Schema: true, Raw: "CREATE TABLE IF NOT EXISTS r (x UInt8) ENGINE = Memory"},
		{Path: "schema/e.sql", Schema: true, Raw: "CREATE TABLE IF NOT EXISTS e (x UInt8) ENGINE = Memory"},
		{Path: "m2.sql", Raw: "REPLACE TABLE r (x UInt8, y String) ENGINE = Memory;\n" +
			"CREATE TABLE x1 (x UInt8) ENGINE = Memory;\nCREATE TABLE x2 (x UInt8) ENGINE = Memory;\n" +
			"DROP TABLE IF EXISTS x1, `x2` SYNC;\nDETACH TABLE e;\nATTACH TABLE e;\n"},
	}
	trace := history(scripts)
	h := trace
	if got := traceNames(h, false); !slices.Equal(got, []string{"a", "b", "c", "d1", "e", "k", "r"}) {
		t.Fatalf("objects %v", got)
	}
	if o := h["r"]; o.Full || o.Verbatim() || o.Definition.Script != 5 {
		t.Errorf("r, replaced: %+v", o)
	}
	if o := h["e"]; !o.Full || o.Definition.Script != 4 {
		t.Errorf("e, detached and attached again: %+v", o)
	}
	if got := traceNames(trace, true); !slices.Equal(got, []string{"b_tmp", "d2", "x1", "x2"}) {
		t.Errorf("gone %v", got)
	}
	if o := h["a"]; o.Definition.Script != 0 || o.LastAlter == nil || o.LastAlter.Script != 2 || o.Verbatim() {
		t.Errorf("a: %+v", o)
	} else if w := o.Places["setting.s"]; w.Text != "${S}" || w.At.Script != 2 {
		t.Errorf("a: the ALTER has a placeholder: %+v", w)
	}
	if o := h["k"]; !o.Verbatim() || !o.Touched || o.Renamed {
		t.Errorf("k: %+v", o)
	}
	if o := h["b"]; !o.Verbatim() || !o.Renamed || o.Definition.Source(scripts) != "CREATE TABLE b_tmp (x UInt8) ENGINE = Memory" {
		t.Errorf("b: %+v", o)
	}
	if o := h["c"]; o.Full || o.Verbatim() {
		t.Errorf("c: %+v", o)
	} else if o.FirstPlaceholder != nil {
		t.Errorf("c: no placeholder")
	}
	if o := h["d1"]; !o.Renamed || o.Definition.Source(scripts) != "CREATE TABLE d2 (x UInt8) ENGINE = Memory" {
		t.Errorf("d1: %+v", o)
	}
}

// TestHistoryPlaces: the places of an object as its statements wrote them last
// (Origin.Places): a CREATE writes all of them, MODIFY SETTING and MODIFY TTL one each,
// RESET SETTING and REMOVE TTL remove one; a RENAME COLUMN of a column the TTL names
// leaves the TTL stale until a MODIFY TTL; a CREATE … AS copies the places of its source.
func TestHistoryPlaces(t *testing.T) {
	trace := history([]Script{
		{Path: "schema/t.sql", Schema: true, Raw: "CREATE TABLE IF NOT EXISTS t (id UInt64, d Date) " +
			"ENGINE = MergeTree ORDER BY id TTL d + INTERVAL ${N} DAY SETTINGS a = ${A}, b = 'x', c = 1"},
		{Path: "m1.sql", Raw: "ALTER TABLE t MODIFY SETTING a = 2, c = ${C}, RESET SETTING b;\n" +
			"ALTER TABLE t RENAME COLUMN d TO d2;\nCREATE TABLE u AS t;\n" +
			"ALTER TABLE t MODIFY TTL d2 + INTERVAL ${M} DAY;\nALTER TABLE t RENAME COLUMN id TO k"},
	})
	o := trace["t"]
	got := map[string]string{}
	for a, w := range o.Places {
		got[a] = w.Text
	}
	want := map[string]string{"setting.a": "", "setting.c": "${C}", "ttl": "d2 + INTERVAL ${M} DAY"}
	if !maps.Equal(got, want) || o.StaleTTL != nil {
		t.Errorf("t: places %v, stale %v", got, o.StaleTTL)
	}
	if got := o.CreationSettings; len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Errorf("creation settings: %+v", got)
	}
	if p := o.Placeholders(); len(p) != 2 || p["setting.a"] != "" {
		t.Errorf("placeholders %v", p)
	}
	u := trace["u"]
	if u.Full || u.Placeholders()["ttl"] == "" {
		t.Errorf("u copies the parameterized TTL of t: %+v", u.Placeholders())
	}
	stale := history([]Script{{Path: "m.sql", Raw: "CREATE TABLE t (d Date) ENGINE = MergeTree ORDER BY d " +
		"TTL d + INTERVAL ${N} DAY;\nALTER TABLE t RENAME COLUMN d TO e"}})["t"]
	if stale.StaleTTL == nil || stale.StaleTTL.Line != 2 {
		t.Errorf("a rename of the column of the TTL: %+v", stale.StaleTTL)
	}
}

// The history must observe a write even when its value is not a supported
// placeholder place. Commas within maps and arrays must not split assignments.
func TestHistoryComplexSettingOverwrite(t *testing.T) {
	for _, value := range []string{"disk(type = 's3', path = 'x')", "{'a': 1, 'b': 2}", "[1, 2]"} {
		t.Run(value, func(t *testing.T) {
			o := history([]Script{
				{Raw: "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}, b = ${M}"},
				{Raw: "ALTER TABLE t MODIFY SETTING a = " + value + ", b = ${K}"},
			})["t"]
			if w := o.Places["setting.a"]; w.Text != "" || w.At.Script != 1 {
				t.Fatalf("literal did not override binding: %+v", w)
			}
			if o.Placeholders()["setting.b"] != "${K}" {
				t.Fatalf("next assignment lost: %+v", o.Placeholders())
			}
		})
	}
}

func TestHistoryCreateSettingWriteOrder(t *testing.T) {
	const prefix = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS "
	for _, tc := range []struct {
		sql, want string
	}{
		{"a = ${N}, a = disk(type = 's3')", ""},
		{"a = ${N}, a = 300", ""},
		{"a = ${N}, a = ${M}", "${M}"},
		{"a = 300, a = ${N}", "${N}"},
	} {
		raw := prefix + tc.sql
		o := history([]Script{{Raw: raw}})["t"]
		if o.Placeholders()["setting.a"] != tc.want || len(o.CreationSettings) != 1 {
			t.Fatalf("%s: %+v", tc.sql, o)
		}
		var got string
		if p, ok := DefinitionPlaces(Statements(raw)[0])["setting.a"]; ok {
			if text := raw[p.Off:p.End]; len(envsub.Scan(text)) > 0 {
				got = text
			}
		}
		if got != tc.want {
			t.Fatalf("%s: effective binding %q, want %q", tc.sql, got, tc.want)
		}
	}
}

func TestHistorySettingWriteOrder(t *testing.T) {
	o := history([]Script{
		{Raw: "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}"},
		{Raw: "ALTER TABLE t MODIFY SETTING a = ${M}, a = disk(type = 's3')"},
	})["t"]
	if len(o.Placeholders()) != 0 || len(o.CreationSettings) != 1 ||
		o.CreationSettings[0].Text != "a = disk(type = 's3')" {
		t.Fatalf("last assignment lost: %+v", o)
	}
}

func TestHistoryNumericSettingOverwrite(t *testing.T) {
	for _, value := range []string{"+300", "-1", "3e+2", "1e-3", ".5", "-.5"} {
		t.Run(value, func(t *testing.T) {
			o := history([]Script{
				{Raw: "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}"},
				{Raw: "ALTER TABLE t MODIFY SETTING a = " + value},
			})["t"]
			if w := o.Places["setting.a"]; w.Text != "" || w.At.Script != 1 {
				t.Fatalf("literal %s did not override binding: %+v", value, w)
			}
		})
	}
}

func TestNameEdit(t *testing.T) {
	for _, c := range []struct{ in, name, want string }{
		{
			"CREATE TABLE b_tmp ON CLUSTER c (x UInt8) ENGINE = Memory", "b",
			"CREATE TABLE IF NOT EXISTS b ON CLUSTER c (x UInt8) ENGINE = Memory",
		},
		{"CREATE OR REPLACE VIEW ${DB}.`v tmp` AS SELECT 1", "v", "CREATE OR REPLACE VIEW `v` AS SELECT 1"},
		{"CREATE TABLE db.`t` (x UInt8) ENGINE = Memory", "t", "CREATE TABLE IF NOT EXISTS `t` (x UInt8) ENGINE = Memory"},
		{"CREATE VIEW v AS SELECT 1", "my view", "CREATE VIEW `my view` AS SELECT 1"},
		{
			"CREATE DICTIONARY IF NOT EXISTS d (k UInt8) PRIMARY KEY k", "d",
			"CREATE DICTIONARY IF NOT EXISTS d (k UInt8) PRIMARY KEY k",
		},
	} {
		if got := NameEdit(c.in, c.name); got != c.want {
			t.Errorf("NameEdit(%s, %s) = %s; want %s", c.in, c.name, got, c.want)
		}
	}
}

// A value inside a string literal means its characters: escaped once per level of
// literals, so the SQL stays valid and the server reads the value back.
func TestCheckRefreshExpansion(t *testing.T) {
	const create = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = "
	for _, tc := range []struct {
		name, raw, value string
		wantError        bool
	}{
		{"scalar", create + "${N}", "+300", false},
		{"extra setting", create + "${N}", "300, max_parts_in_total = 1000", true},
		{"quoted string", "SELECT '${N}'", "a'; DROP TABLE t; --", false},
		{"data expression", "SELECT ${N}", "1 + 2", false},
		{"extra statement", "SELECT ${N}", "1; DROP TABLE t", true},
		{"rename target", "RENAME TABLE t TO ${N}", "other", true},
		{"extra alter command", "ALTER TABLE t MODIFY TTL ${N}", "d + INTERVAL 1 DAY, ADD COLUMN x UInt8", true},
		{"ttl expression", "ALTER TABLE t MODIFY TTL d + INTERVAL ${N} DAY", "1", false},
		{"database qualifier", "ALTER TABLE ${N}.t MODIFY SETTING a = 1", "scratch", false},
		{"data target", "INSERT INTO ${N} VALUES (1)", "other", false},
		{"new statement kind", "${N}", "DROP TABLE t", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expanded, err := Prepare(tc.raw, envsub.MapLookup(map[string]string{"N": tc.value}))
			if err != nil {
				t.Fatal(err)
			}
			err = CheckRefreshExpansion(tc.raw, expanded, "N", tc.value)
			if (err != nil) != tc.wantError {
				t.Fatalf("got %v, want error %v", err, tc.wantError)
			}
		})
	}
}

func TestExpandEscapesLiterals(t *testing.T) {
	lookup := envsub.MapLookup(map[string]string{"P": `co'h\use`, "N": "1"})
	for _, c := range []struct{ in, want string }{
		{"SELECT ${N}", "SELECT 1"},
		{"PASSWORD '${P}'", `PASSWORD 'co\'h\\use'`},
		{"QUERY 'SELECT 1 WHERE p = \\'${P}\\' AND n = ${N}'", `QUERY 'SELECT 1 WHERE p = \'co\\\'h\\\\use\' AND n = 1'`},
		{"QUERY 'SELECT 1 WHERE p = ''${P}'''", `QUERY 'SELECT 1 WHERE p = ''co\\\'h\\\\use'''`},
		{"QUERY 'SELECT 1\\n-- it''s\nWHERE p = ${P}'", "QUERY 'SELECT 1\\n-- it''s\nWHERE p = co\\'h\\\\use'"},
		{"x = $t$ ${P} $t$", `x = $t$ co'h\use $t$`},
	} {
		got, err := Expand(c.in, lookup)
		if err != nil || got != c.want {
			t.Errorf("Expand(%s) = %s, %v; want %s", c.in, got, err, c.want)
		}
	}
}

// The server reads // as a comment to the end of the line: an apostrophe or a ; in it
// is not SQL.
func TestSlashComment(t *testing.T) {
	st := Statements("SELECT 1 // don't; ok\n, 2;\nSELECT 3")
	if len(st) != 2 || st[0].Text() != "SELECT 1 , 2" || st[1].Text() != "SELECT 3" {
		t.Fatalf("statements: %+v", st)
	}
}

func TestRedactor(t *testing.T) {
	lookup := envsub.MapLookup(map[string]string{"P": `co'h\use`, "BROKERS": "k:9092", "N": "1", "PP": "co'h"})
	var r *Redactor
	if got := r.Redact("x"); got != "x" {
		t.Fatalf("nil: %s", got)
	}
	r = &Redactor{}
	src := "PASSWORD '${P}' ${BROKERS} ${N} ${PP} QUERY 'p = \\'${P}\\''"
	r.Add(src, lookup)
	r.Add("${MISSING} ${", lookup)
	sql, err := Expand(src, lookup)
	if err != nil {
		t.Fatal(err)
	}
	// The longest value first: co'h is a prefix of co'h\use. N is too short to hide.
	want := "PASSWORD '${P}' ${BROKERS} 1 ${PP} QUERY 'p = \\'${P}\\''"
	if got := r.Redact(sql); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := r.Redact("code: 62, Syntax error: " + `co'h\use`); got != "code: 62, Syntax error: ${P}" {
		t.Errorf("error: %s", got)
	}
	// Every occurrence, also glued to other text: a secret after Bearer is hidden, and
	// so is a database name inside a longer name (harmless in an error).
	r.Add("${DB} ${TOKEN}", envsub.MapLookup(map[string]string{"DB": "reports", "TOKEN": "t0ken"}))
	got := r.Redact("'Bearert0ken' reports.t reports__daily")
	if want := "'Bearer${TOKEN}' ${DB}.t ${DB}__daily"; got != want {
		t.Errorf("glued: got %s, want %s", got, want)
	}
}

// TestChanges: the objects a statement changes, qualified as written.
func TestChanges(t *testing.T) {
	for src, want := range map[string]string{
		"CREATE TABLE IF NOT EXISTS t ON CLUSTER c (a UInt8) ENGINE = Memory":         "t",
		"CREATE MATERIALIZED VIEW IF NOT EXISTS mv TO ${DB}.dst AS SELECT 1 FROM src": "mv ${DB}.dst",
		"ALTER TABLE IF EXISTS db.t ON CLUSTER c DROP COLUMN a":                       "db.t",
		"DROP TABLE IF EXISTS t SYNC":                                                 "t",
		"DROP TABLE IF EXISTS a, db.`b` ON CLUSTER c SYNC":                            "a db.b",
		"DROP MATERIALIZED VIEW mv":                                                   "mv",
		"CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO dst AS SELECT 1":          "r dst",
		"CREATE MATERIALIZED VIEW m ENGINE = Memory AS SELECT 1 AS to":                "m",
		"DROP VIEW IF EXISTS v":                                                       "v",
		"DETACH DICTIONARY d":                                                         "d",
		"TRUNCATE TABLE IF EXISTS t":                                                  "t",
		"TRUNCATE t":                                                                  "t",
		"INSERT INTO TABLE t SELECT 1":                                                "t",
		"INSERT INTO FUNCTION s3('u') SELECT 1":                                       "",
		"DELETE FROM t WHERE 1":                                                       "t",
		"UPDATE t SET a = 1 WHERE 1":                                                  "t",
		"RENAME TABLE a TO b, db.c TO d ON CLUSTER x":                                 "a b db.c d",
		"EXCHANGE TABLES a AND b":                                                     "a b",
		"OPTIMIZE TABLE t FINAL":                                                      "",
		"SELECT 1":                                                                    "",
	} {
		var got []string
		for _, n := range Changes(Statements(src)[0]) {
			if n.Database != "" {
				got = append(got, n.Database+"."+n.Name)
			} else {
				got = append(got, n.Name)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: got %q, want %q", src, got, want)
		}
	}
}

// TestKeep: the settings of a CREATE TABLE are read from its own SETTINGS clause and
// added to a dumped one; EMPTY goes before DEFINER, SQL SECURITY or AS.
func TestKeep(t *testing.T) {
	st := Statements("CREATE TABLE t (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY tuple() " +
		"SETTINGS allow_suspicious_low_cardinality_types = 1, index_granularity = 8192 COMMENT 'c'")[0]
	got := TableSettings(st)
	if len(got) != 2 || got[0].Name != "allow_suspicious_low_cardinality_types" ||
		got[0].Text != "allow_suspicious_low_cardinality_types = 1" || got[1].Name != "index_granularity" {
		t.Fatalf("settings %+v", got)
	}
	if s := TableSettings(Statements("CREATE TABLE t ENGINE = Memory AS SELECT 1 SETTINGS max_threads = 1")[0]); s != nil {
		t.Errorf("the settings of the query: %+v", s)
	}
	add := got[:1]
	for src, want := range map[string]string{
		"CREATE TABLE t (x UInt8) ENGINE = MergeTree ORDER BY x SETTINGS index_granularity = 8192;\n": "CREATE TABLE t " +
			"(x UInt8) ENGINE = MergeTree ORDER BY x SETTINGS allow_suspicious_low_cardinality_types = 1, " +
			"index_granularity = 8192;\n",
		"CREATE TABLE t (x UInt8) ENGINE = Memory COMMENT 'c'": "CREATE TABLE t (x UInt8) ENGINE = Memory " +
			"SETTINGS allow_suspicious_low_cardinality_types = 1 COMMENT 'c'",
		"CREATE TABLE t (x UInt8) ENGINE = Memory;\n": "CREATE TABLE t (x UInt8) ENGINE = Memory " +
			"SETTINGS allow_suspicious_low_cardinality_types = 1;\n",
	} {
		if got := WithSettings(src, add); got != want {
			t.Errorf("WithSettings(%q):\n%s\nwant\n%s", src, got, want)
		}
	}
	for src, want := range map[string]string{
		"CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO t (`x` UInt8) DEFINER = default SQL SECURITY DEFINER " +
			"AS SELECT 1 AS x": "CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO t (`x` UInt8) EMPTY " +
			"DEFINER = default SQL SECURITY DEFINER AS SELECT 1 AS x",
		"CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO t AS SELECT 1": "CREATE MATERIALIZED VIEW r REFRESH " +
			"EVERY 1 HOUR TO t EMPTY AS SELECT 1",
		"CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO t EMPTY AS SELECT 1": "CREATE MATERIALIZED VIEW r " +
			"REFRESH EVERY 1 HOUR TO t EMPTY AS SELECT 1",
	} {
		if got := WithEmpty(src); got != want {
			t.Errorf("WithEmpty(%q):\n%s", src, got)
		}
	}
}

// TestHistoryCopies: a copy inherits the places of what it copies, through a chain of
// copies and REPLACE TABLE … AS. Sources outside the history contribute no
// known bindings.
func TestHistoryCopies(t *testing.T) {
	h := history([]Script{
		{Path: "schema/peer.sql", Schema: true, Raw: "CREATE TABLE IF NOT EXISTS peer (id UInt64) ENGINE = MergeTree " +
			"ORDER BY id SETTINGS a = ${N}"},
		{Path: "m.sql", Raw: "CREATE TABLE mid AS peer;\nCREATE TABLE t AS mid;\nREPLACE TABLE r AS peer;\n" +
			"CREATE TABLE u AS outside;\nCREATE TABLE v AS u;\nCREATE TABLE w AS SELECT 1 AS id"},
	})
	for _, name := range []string{"mid", "t", "r"} {
		if h[name].Placeholders()["setting.a"] == "" {
			t.Errorf("%s copies %+v", name, h[name].Placeholders())
		}
	}
	for _, name := range []string{"u", "v", "w"} {
		if len(h[name].Placeholders()) != 0 {
			t.Errorf("%s: invented bindings %+v", name, h[name].Placeholders())
		}
	}
}

// history is the unfiltered trace used by the lexical unit tests.
func history(scripts []Script) Trace { return History(scripts, nil) }

// Supported writes on an incomplete definition do not create unresolved provenance.
// Ignore the special database variable.
func TestIncompleteHistoryFirstPlaceholder(t *testing.T) {
	scripts := []Script{
		{Raw: "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id"},
		{Raw: "CREATE TABLE copy AS ${DB}.src"},
		{Raw: "ALTER TABLE copy MODIFY SETTING parts_to_throw_insert = ${N}"},
		{Raw: "ALTER TABLE copy MODIFY SETTING parts_to_throw_insert = 300"},
		{Raw: "ALTER TABLE copy MODIFY SETTING parts_to_throw_insert = ${M}"},
		{Raw: "RENAME TABLE copy TO renamed"},
	}
	o := History(scripts, func(p envsub.Placeholder) bool { return p.Name != "DB" })["renamed"]
	if o == nil || !o.Touched || !o.Renamed || o.FirstPlaceholder != nil ||
		o.Placeholders()["setting.parts_to_throw_insert"] != "${M}" {
		t.Fatalf("incomplete definition: %+v", o)
	}
	if o := history(scripts)["renamed"]; o.FirstPlaceholder == nil || o.FirstPlaceholder.Script != 1 {
		t.Fatalf("unfiltered definition: %+v", o)
	}
}

// Unresolved column bindings follow copies even when storage is explicit.
func TestCopyUnresolvedColumnBinding(t *testing.T) {
	h := history([]Script{
		{Raw: "CREATE TABLE src (id UInt64 DEFAULT ${N}) ENGINE = MergeTree ORDER BY id"},
		{Raw: "CREATE TABLE implicit AS src"},
		{Raw: "CREATE TABLE explicit AS src ENGINE = MergeTree ORDER BY id"},
		{Raw: "CREATE TABLE indirect AS explicit"},
	})
	for _, name := range []string{"src", "implicit", "explicit", "indirect"} {
		if o := h[name]; o.FirstPlaceholder == nil || o.FirstPlaceholder.Script != 0 {
			t.Fatalf("%s: unresolved binding lost: %+v", name, o)
		}
	}
}

// A copy snapshots only the inherited placeholder addresses. Later changes of its
// source cannot mutate the snapshot, and a literal overrides an inherited address
// when another object copies the intermediate table.
func TestCopiedPlaceholderOverrides(t *testing.T) {
	scripts := []Script{
		{Raw: "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}, b = '${DB}'"},
		{Raw: "CREATE TABLE mid AS src"},
		{Raw: "ALTER TABLE src MODIFY SETTING a = 1"},
		{Raw: "CREATE TABLE before_override AS mid"},
		{Raw: "ALTER TABLE mid MODIFY SETTING a = 2"},
		{Raw: "CREATE TABLE after_override AS mid"},
		{Raw: "CREATE TABLE copy_of_src AS src"},
		{Raw: "CREATE TABLE reset_mid AS before_override"},
		{Raw: "ALTER TABLE reset_mid RESET SETTING a"},
		{Raw: "CREATE TABLE after_reset AS reset_mid"},
	}
	h := History(scripts, func(p envsub.Placeholder) bool { return p.Name != "DB" })
	for _, name := range []string{"after_override", "copy_of_src", "after_reset"} {
		if len(h[name].Placeholders()) != 0 {
			t.Errorf("%s: unexpected inherited bindings %+v", name, h[name].Placeholders())
		}
	}
	if h["mid"].Places["setting.a"].At.Script != 4 || len(h["mid"].Placeholders()) != 0 {
		t.Fatal("literal overwrite must keep its writer and remove the binding")
	}
	if h["before_override"].Placeholders()["setting.a"] != "${N}" {
		t.Fatal("later writes to the source changed the snapshot")
	}
	if len(h["reset_mid"].Placeholders()) != 0 {
		t.Fatal("RESET must clear the active binding")
	}
}

// Copying an incomplete origin must not erase a refusal, even if the source
// is dropped; a stale TTL is also part of the inherited provenance.
func TestCopyPreservesUnresolvedProvenance(t *testing.T) {
	h := history([]Script{
		{Raw: "CREATE TABLE src (id UInt64, d Date) ENGINE = MergeTree ORDER BY id TTL d + INTERVAL ${N} DAY"},
		{Raw: "ALTER TABLE src RENAME COLUMN d TO d2"},
		{Raw: "CREATE TABLE copy AS src"},
		{Raw: "REPLACE TABLE repl AS src"},
		{Raw: "CREATE TABLE indirect AS repl"},
		{Raw: "DROP TABLE src; DROP TABLE repl"},
	})
	if o := h["copy"]; o.StaleTTL == nil || o.StaleTTL.Script != 1 {
		t.Fatalf("copy lost stale TTL: %+v", o)
	}
	if o := h["indirect"]; o.FirstPlaceholder == nil || o.FirstPlaceholder.Script != 3 {
		t.Fatalf("copy lost unresolved REPLACE provenance: %+v", o)
	}
}

// traceNames selects names by their final state for assertions.
func traceNames(trace Trace, gone bool) []string {
	var names []string
	for name, o := range trace {
		if (o == nil) == gone {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func TestTraceStates(t *testing.T) {
	trace := history([]Script{{Raw: "CREATE TABLE live (id UInt64) ENGINE = Memory; DROP TABLE gone; CREATE TABLE again (id UInt64) ENGINE = Memory; DROP TABLE again; CREATE TABLE again (id UInt64) ENGINE = Memory"}})
	if trace.Gone("unknown") || trace["unknown"] != nil || !trace.Gone("gone") ||
		trace["gone"] != nil || trace.Gone("live") || trace["live"] == nil ||
		trace.Gone("again") || trace["again"] == nil {
		t.Fatalf("trace states: %+v", trace)
	}
}

// A qualified external table must not inherit the bindings of a local namesake.
// Unknown attachments and their copies contribute no bindings.
func TestHistoryUnknownSources(t *testing.T) {
	scripts := []Script{{Raw: "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}; " +
		"CREATE TABLE external_copy AS external.src; " +
		"CREATE TABLE indirect AS external_copy; " +
		"CREATE TABLE local_copy AS ${DB}.src; " +
		"REPLACE TABLE src AS external.src; " +
		"ATTACH TABLE attached; CREATE TABLE attached_copy AS attached"}}
	h := History(scripts, func(p envsub.Placeholder) bool { return p.Name != "DB" })
	for _, name := range []string{"external_copy", "indirect", "src", "attached", "attached_copy"} {
		if len(h[name].Placeholders()) != 0 {
			t.Errorf("%s: invented bindings %+v", name, h[name].Placeholders())
		}
	}
	if h["local_copy"].Placeholders()["setting.a"] != "${N}" {
		t.Fatal("project database variable must resolve to the local source")
	}
}

// Conditional no-op DDL must not erase a live or detached definition.
func TestHistoryConditionalAttachDetach(t *testing.T) {
	const create = "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}"
	for _, tc := range []struct {
		name, sql string
	}{
		{"repeat detach", "DETACH TABLE t; DETACH TABLE IF EXISTS t; ATTACH TABLE t"},
		{"drop detached", "DETACH TABLE t; DROP TABLE IF EXISTS t; ATTACH TABLE t"},
		{"attach live", "ATTACH TABLE IF NOT EXISTS t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = 300"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := history([]Script{{Raw: create + "; " + tc.sql}})["t"]
			if o == nil || !o.Full || o.Placeholders()["setting.a"] != "${N}" {
				t.Fatalf("no-op lost original definition: %+v", o)
			}
		})
	}
}

// DETACH metadata is consumed on ATTACH; a later recreation or DROP must not
// leave a stale origin available to a subsequent attachment.
func TestHistoryDetachedOriginLifecycle(t *testing.T) {
	h := history([]Script{{Raw: "CREATE TABLE t (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS a = ${N}; " +
		"DETACH TABLE t; ATTACH TABLE t; CREATE TABLE before_drop AS t; " +
		"DROP TABLE t; ATTACH TABLE t; CREATE TABLE after_drop AS t"}})
	if h["before_drop"].Placeholders()["setting.a"] != "${N}" {
		t.Fatal("known detached definition must preserve its binding")
	}
	if len(h["after_drop"].Placeholders()) != 0 {
		t.Fatal("attachment must not resurrect a stale definition")
	}
}
