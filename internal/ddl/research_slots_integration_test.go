//go:build integration && research

package ddl_test

// The slot prototype (research_slots.go) against the server: for each history, the
// placeholders put into the server's DDL slot by slot must expand, with other values,
// to the DDL the same history gives with those values. Run with
//
//	go test -tags integration,research -run TestResearchSlots -v ./internal/ddl/

import (
	"database/sql"
	"maps"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

func TestResearchSlots(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single only")
	}
	run := map[string]string{"A": "x", "B": "x", "N": "300", "M": "300", "P": "", "R": "0.950", "PW": "secret"}
	alt := map[string]string{"A": "y", "B": "z", "N": "400", "M": "500", "P": "stg_", "R": "0.9", "PW": "other"}
	tbl := func(cols, tail string) string {
		return "CREATE TABLE t (id UInt64" + cols + ") ENGINE = MergeTree ORDER BY id" + tail
	}
	col := func(def string) string { return ", c String DEFAULT '" + def + "'" }
	cases := []struct {
		name    string
		before  []string // objects the history needs, without placeholders
		history []string
		want    []string // in the result
	}{
		{name: "alter column: placeholder to equal literal",
			history: []string{tbl(col("${A}"), ""), "ALTER TABLE t MODIFY COLUMN c DEFAULT 'x'"}, want: []string{"DEFAULT 'x'"}},
		{name: "alter column: placeholder to another", history: []string{tbl(col("${A}"), ""),
			"ALTER TABLE t MODIFY COLUMN c DEFAULT '${B}'"}, want: []string{"'${B}'"}},
		{name: "alter setting: placeholder to another", history: []string{tbl("", " SETTINGS parts_to_throw_insert = ${N}"),
			"ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}"}, want: []string{"parts_to_throw_insert = ${M}"}},
		{name: "alter setting: placeholder to equal literal", history: []string{
			tbl("", " SETTINGS parts_to_throw_insert = ${N}"), "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = 300"},
			want: []string{"parts_to_throw_insert = 300"}},
		{name: "alter setting: reset", history: []string{tbl("", " SETTINGS parts_to_throw_insert = ${N}"),
			"ALTER TABLE t RESET SETTING parts_to_throw_insert"}},
		{name: "alter setting: three ALTERs", history: []string{tbl("", " SETTINGS parts_to_throw_insert = ${N}"),
			"ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}", "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = 300"},
			want: []string{"parts_to_throw_insert = 300"}},
		{name: "alter comment: placeholder to another", history: []string{tbl("", " COMMENT '${A}'"),
			"ALTER TABLE t MODIFY COMMENT '${B}'"}, want: []string{"COMMENT '${B}'"}},
		{name: "alter neighbour column to the value of a placeholder", history: []string{
			tbl(col("${A}")+", e String DEFAULT 'y'", ""), "ALTER TABLE t MODIFY COLUMN e DEFAULT 'x'"},
			want: []string{"`c` String DEFAULT '${A}'", "`e` String DEFAULT 'x'"}},
		{name: "alter: add a column with a new placeholder", history: []string{tbl(col("${A}"), ""),
			"ALTER TABLE t ADD COLUMN e String DEFAULT '${B}'"}, want: []string{"'${A}'", "'${B}'"}},
		{name: "alter: ADD COLUMN IF NOT EXISTS of an existing one", history: []string{tbl(col("${A}"), ""),
			"ALTER TABLE t ADD COLUMN IF NOT EXISTS c String DEFAULT '${B}'"}, want: []string{"'${A}'"}},
		{name: "alter ttl: INTERVAL placeholder (code)", history: []string{tbl(", d Date", " TTL d + INTERVAL 30 DAY"),
			"ALTER TABLE t MODIFY TTL d + INTERVAL ${N} DAY"}, want: []string{"toIntervalDay(${N})"}},
		{name: "alter: composite placeholder to the equal literal", history: []string{tbl(col("${P}orders"), ""),
			"ALTER TABLE t MODIFY COLUMN c DEFAULT 'orders'"}, want: []string{"DEFAULT 'orders'"}},
		{name: "alter: drop a templated column, add it with the equal literal", history: []string{tbl(col("${A}"), ""),
			"ALTER TABLE t DROP COLUMN c", "ALTER TABLE t ADD COLUMN c String DEFAULT 'x'"}, want: []string{"DEFAULT 'x'"}},
		{name: "alter: rename a templated column", history: []string{tbl(col("${A}"), ""),
			"ALTER TABLE t RENAME COLUMN c TO c2"}, want: []string{"`c2` String DEFAULT '${A}'"}},
		{name: "alter: two placeholders of one literal to the equal literal", history: []string{
			tbl(col("${A}_${B}"), ""), "ALTER TABLE t MODIFY COLUMN c DEFAULT 'x_x'"}, want: []string{"DEFAULT 'x_x'"}},
		{name: "alter: touch an object whose setting value the server normalises", history: []string{
			tbl("", " SETTINGS ratio_of_defaults_for_sparse_serialization = ${R}"), "ALTER TABLE t MODIFY COMMENT 'touched'"},
			want: []string{"= ${R}"}},
		{name: "full create: TTL INTERVAL placeholder", history: []string{tbl(", d Date", " TTL d + INTERVAL ${N} DAY")},
			want: []string{"toIntervalDay(${N})"}},
		{name: "full create: a setting value the server normalises",
			history: []string{tbl("", " SETTINGS ratio_of_defaults_for_sparse_serialization = ${R}")}, want: []string{"= ${R}"}},
		{name: "full create: a value also a literal elsewhere",
			history: []string{tbl(col("${A}")+", e String DEFAULT 'x', f String DEFAULT '${B}'", "")},
			want:    []string{"`c` String DEFAULT '${A}'", "`e` String DEFAULT 'x'", "`f` String DEFAULT '${B}'"}},
		{name: "mv: modify query, placeholder to equal literal",
			before: []string{"CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id",
				"CREATE TABLE dst (id UInt64, s String) ENGINE = MergeTree ORDER BY id"},
			history: []string{"CREATE MATERIALIZED VIEW t TO dst AS SELECT id, '${A}' AS s FROM src",
				"ALTER TABLE t MODIFY QUERY SELECT id, 'x' AS s FROM src"}, want: []string{"'x' AS s"}},
		{name: "mv: a placeholder in the query", before: []string{"CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id",
			"CREATE TABLE dst (id UInt64, s String) ENGINE = MergeTree ORDER BY id"},
			history: []string{"CREATE MATERIALIZED VIEW t TO dst AS SELECT id, '${P}orders' AS s FROM src WHERE id != ${N}"},
			want:    []string{"'${P}orders' AS s", "id != ${N}"}},
		{name: "kafka: hidden password, ALTER of another slot", history: []string{
			"CREATE TABLE t (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:1', kafka_topic_list = 't', " +
				"kafka_group_name = 'g', kafka_format = 'JSONEachRow', kafka_sasl_mechanism = 'PLAIN', kafka_sasl_username = 'u', " +
				"kafka_sasl_password = '${PW}', kafka_security_protocol = 'sasl_plaintext'",
			"ALTER TABLE t MODIFY COMMENT 'paused'"}, want: []string{"kafka_sasl_password = '${PW}'"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			install := func(vars map[string]string) (*sql.DB, string) {
				db := chtest.Database(t, env)
				for _, st := range append(slicesClone(c.before), c.history...) {
					x, err := sqlfile.Expand(st, lookup(vars))
					if err != nil {
						t.Fatal(err)
					}
					if _, err := db.ExecContext(ctx, x); err != nil {
						t.Fatalf("%s: %v", x, err)
					}
				}
				k, err := ddl.NewCanonicalizer(ctx, db, nil)
				if err != nil {
					t.Fatal(err)
				}
				var raw string
				if err := db.QueryRowContext(ctx, "SHOW CREATE TABLE t").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				canonical, err := k.Canonical(ctx, raw)
				if err != nil {
					t.Fatal(err)
				}

				return db, canonical
			}
			db, target := install(run)
			_, other := install(alt)
			isVar := func(envsub.Placeholder) bool { return true }
			// Fold the history: the last statement that wrote a slot gives its text.
			slots := map[string]string{} // path → text with placeholders; "" no placeholder
			columns := map[string]bool{}
			for i, st := range c.history {
				m, err := ddl.MarkSlots(st, lookup(run), isVar)
				if err != nil {
					t.Fatal(err)
				}
				var f string
				if err := db.QueryRowContext(ctx, "SELECT formatQuerySingleLine(?)", m.SQL).Scan(&f); err != nil {
					t.Fatalf("format %s: %v", m.SQL, err)
				}
				if i == 0 {
					for p, s := range ddl.SlotsOf(f) {
						if strings.HasPrefix(p, "column.") {
							columns[strings.Split(p, ".")[1]] = true
						}
						if txt := f[s.Off:s.End]; m.HasMarker(txt) {
							slots[p] = m.Unmark(txt)
						}
					}
					for _, name := range ddl.ColumnNames(f) {
						columns[name] = true
					}

					continue
				}
				writes, renamed, ok := ddl.WritesOfAlter(f, columns)
				if !ok {
					t.Fatalf("an ALTER the prototype cannot follow: %s", f)
				}
				for from, to := range renamed {
					for p, txt := range maps.Clone(slots) {
						if rest, found := strings.CutPrefix(p, "column."+from+"."); found {
							delete(slots, p)
							slots["column."+to+"."+rest] = txt
						}
					}
				}
				for p, w := range writes {
					delete(slots, p)
					if !w.Absent && m.HasMarker(w.Text) {
						slots[p] = m.Unmark(w.Text)
					}
				}
			}
			got, err := ddl.Transplant(target, slots)
			if err != nil {
				t.Fatalf("transplant: %v", err)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("without %s", w)
				}
			}
			k, err := ddl.NewCanonicalizer(ctx, db, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, vv := range []struct {
				vars map[string]string
				want string
			}{{run, target}, {alt, other}} {
				x, err := sqlfile.Expand(got, lookup(vv.vars))
				if err != nil {
					t.Fatal(err)
				}
				c, err := k.Canonical(ctx, x)
				if err != nil {
					t.Fatal(err)
				}
				if same, err := k.Same(ctx, c, vv.want); err != nil || !same {
					t.Errorf("expanded with %v:\n%s\nwant\n%s", vv.vars, c, vv.want)
				}
			}
			t.Logf("SLOTS|%s|%s", c.name, got)
		})
	}
}

func lookup(vars map[string]string) envsub.Lookup {
	return func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }
