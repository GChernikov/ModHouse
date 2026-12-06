//go:build integration && research

package engine_test

// Research of 2026-12-06 (docs/research/PARAMETRISATION.md): how schema refresh keeps
// the placeholders of an object when a migration changes it while the values of the
// refresh do not tell the change. Not part of the CI: run with
//
//	go test -tags integration,research -run TestResearchParams -v ./internal/engine/
//
// Every case prints one line "RESULT|<case>|<outcome>|<detail>":
//
//	ok       the file holds what the migration means, a fresh install of it with other
//	         values equals the upgrade with them, a second refresh keeps it verbatim;
//	refused  refresh fails loudly (the detail is its error);
//	silent   refresh succeeds and the fresh install with other values differs from
//	         the upgrade with them: the parametrisation is lost;
//	file     no difference with these values, but the file is not what was expected;
//	lock     the files are right, but schema.lock does not match a fresh install of
//	         them with other values (adopt and CheckSchemaLock fail there);
//	unstable a second refresh changes the file.

import (
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

type researchCase struct {
	name      string
	schema    map[string]string // schema files of the base, by object
	migration string
	object    string   // the object whose file is checked
	want      []string // substrings of its file
	unwanted  []string
	run, alt  engine.Vars // override the defaults
}

func TestResearchParams(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single only")
	}
	tbl := func(name, cols, tail string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + " (id UInt64" + cols + ") ENGINE = MergeTree ORDER BY id" + tail
	}
	col := func(def string) string { return ", c String DEFAULT '" + def + "'" }
	setting := func(v string) string { return " SETTINGS parts_to_throw_insert = " + v }
	re := func(name, create string) string { return "DROP TABLE IF EXISTS " + name + " SYNC;\n" + create }
	cases := []researchCase{
		// Full CREATE of a migration (PR #16 covers these with its rule).
		{name: "create: literal to placeholder, equal value", schema: map[string]string{"t": tbl("t", col("x"), "")},
			migration: re("t", tbl("t", col("${A}"), "")), object: "t", want: []string{"'${A}'"}},
		{name: "create: placeholder to another, equal values", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: re("t", tbl("t", col("${B}"), "")), object: "t", want: []string{"'${B}'"}, unwanted: []string{"${A}"}},
		{name: "create: setting placeholder to literal, equal value",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: re("t", tbl("t", "", setting("300"))), object: "t", want: []string{"= 300"}, unwanted: []string{"${N}"}},
		// ALTER: the slot a statement writes.
		{name: "alter column: placeholder to equal literal", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "ALTER TABLE t MODIFY COLUMN c DEFAULT 'x'", object: "t",
			want: []string{"'x'"}, unwanted: []string{"${A}"}},
		{name: "alter column: placeholder to another, equal values", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "ALTER TABLE t MODIFY COLUMN c DEFAULT '${B}'", object: "t",
			want: []string{"'${B}'"}, unwanted: []string{"${A}"}},
		{name: "alter setting: placeholder to another, equal values",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}", object: "t",
			want: []string{"${M}"}, unwanted: []string{"${N}"}},
		{name: "alter setting: placeholder to equal literal", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = 300", object: "t",
			want: []string{"= 300"}, unwanted: []string{"${N}"}},
		{name: "alter setting: reset", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t RESET SETTING parts_to_throw_insert", object: "t",
			unwanted: []string{"${N}", "parts_to_throw_insert"}},
		{name: "alter setting: three ALTERs of one slot, equal values",
			schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M};\n" +
				"ALTER TABLE t MODIFY SETTING parts_to_throw_insert = 300", object: "t",
			want: []string{"= 300"}, unwanted: []string{"${N}", "${M}"}},
		{name: "alter comment: placeholder to another, equal values",
			schema:    map[string]string{"t": tbl("t", "", " COMMENT '${A}'")},
			migration: "ALTER TABLE t MODIFY COMMENT '${B}'", object: "t",
			want: []string{"'${B}'"}, unwanted: []string{"${A}"}},
		{name: "alter neighbour column to the value of a placeholder",
			schema:    map[string]string{"t": tbl("t", col("${A}")+", e String DEFAULT 'y'", "")},
			migration: "ALTER TABLE t MODIFY COLUMN e DEFAULT 'x'", object: "t",
			want: []string{"`c` String DEFAULT '${A}'", "`e` String DEFAULT 'x'"}},
		{name: "alter: add a column with a new placeholder", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "ALTER TABLE t ADD COLUMN e String DEFAULT '${B}'", object: "t",
			want: []string{"'${A}'", "'${B}'"}},
		{name: "alter: ADD COLUMN IF NOT EXISTS of an existing one", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "ALTER TABLE t ADD COLUMN IF NOT EXISTS c String DEFAULT '${B}'", object: "t",
			want: []string{"'${A}'"}, unwanted: []string{"${B}"}},
		{name: "alter ttl: INTERVAL placeholder (code)",
			schema:    map[string]string{"t": tbl("t", ", d Date", " TTL d + INTERVAL 30 DAY")},
			migration: "ALTER TABLE t MODIFY TTL d + INTERVAL ${N} DAY", object: "t", want: []string{"${N}"}},
		{name: "alter: composite placeholder to the equal literal",
			schema:    map[string]string{"t": tbl("t", col("${P}orders"), "")},
			migration: "ALTER TABLE t MODIFY COLUMN c DEFAULT 'orders'", object: "t",
			want: []string{"'orders'"}, unwanted: []string{"${P}"}},
		// Controls and more slots.
		{name: "control: reset of a literal setting", schema: map[string]string{"t": tbl("t", "", setting("300"))},
			migration: "ALTER TABLE t RESET SETTING parts_to_throw_insert", object: "t",
			unwanted: []string{"parts_to_throw_insert"}},
		{name: "control: neighbour column to another value",
			schema:    map[string]string{"t": tbl("t", col("${A}")+", e String DEFAULT 'y'", "")},
			migration: "ALTER TABLE t MODIFY COLUMN e DEFAULT 'w'", object: "t",
			want: []string{"`c` String DEFAULT '${A}'", "`e` String DEFAULT 'w'"}},
		{name: "alter: rename a templated column", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "ALTER TABLE t RENAME COLUMN c TO c2", object: "t", want: []string{"`c2` String DEFAULT '${A}'"}},
		{name: "alter: drop a templated column, add it with the equal literal",
			schema:    map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "ALTER TABLE t DROP COLUMN c;\nALTER TABLE t ADD COLUMN c String DEFAULT 'x'", object: "t",
			want: []string{"'x'"}, unwanted: []string{"${A}"}},
		{name: "alter: two placeholders of one literal to the equal literal",
			schema:    map[string]string{"t": tbl("t", col("${A}_${B}"), "")},
			migration: "ALTER TABLE t MODIFY COLUMN c DEFAULT 'x_x'", object: "t",
			want: []string{"'x_x'"}, unwanted: []string{"${A}", "${B}"}},
		{name: "mv: modify query, placeholder to equal literal",
			schema: map[string]string{
				"src": tbl("src", "", ""), "dst": tbl("dst", ", s String", ""),
				"mv": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv TO dst AS SELECT id, '${A}' AS s FROM src",
			},
			migration: "ALTER TABLE mv MODIFY QUERY SELECT id, 'x' AS s FROM src", object: "mv",
			want: []string{"'x'"}, unwanted: []string{"${A}"}},
		{name: "kafka: hidden password, ALTER of another setting",
			schema: map[string]string{"k": "CREATE TABLE IF NOT EXISTS k (s String) ENGINE = Kafka SETTINGS " +
				"kafka_broker_list = 'localhost:1', kafka_topic_list = 't', kafka_group_name = 'g', kafka_format = 'JSONEachRow', " +
				"kafka_sasl_mechanism = 'PLAIN', kafka_sasl_username = 'u', kafka_sasl_password = '${PW}', " +
				"kafka_security_protocol = 'sasl_plaintext', kafka_num_consumers = 1"},
			migration: "ALTER TABLE k MODIFY COMMENT 'paused'", object: "k",
			want: []string{"'${PW}'"}, unwanted: []string{"[HIDDEN]"}},
		{name: "full create: TTL INTERVAL placeholder, the lock entry",
			schema:    map[string]string{"t": tbl("t", ", d Date", "")},
			migration: re("t", tbl("t", ", d Date", " TTL d + INTERVAL ${N} DAY")), object: "t", want: []string{"INTERVAL ${N} DAY"}},
		{name: "alter: touch an object whose setting value the server normalises",
			schema: map[string]string{"t": tbl("t", "", " SETTINGS ratio_of_defaults_for_sparse_serialization = ${R}")},
			migration: "ALTER TABLE t MODIFY COMMENT 'touched'", object: "t", want: []string{"${R}"},
			run: engine.Vars{"R": "0.950"}, alt: engine.Vars{"R": "0.9"}},
		{name: "full create: a setting value the server normalises",
			schema:    map[string]string{"t": tbl("t", "", "")},
			migration: re("t", tbl("t", "", " SETTINGS ratio_of_defaults_for_sparse_serialization = ${R}")), object: "t",
			want: []string{"${R}"}, run: engine.Vars{"R": "0.950"}, alt: engine.Vars{"R": "0.9"}},
		// Moves.
		{name: "rename a templated table", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "RENAME TABLE t TO t2", object: "t2", want: []string{"'${A}'"}},
		{name: "exchange two templated tables, equal values",
			schema:    map[string]string{"t": tbl("t", col("${A}"), ""), "u": tbl("u", col("${B}"), "")},
			migration: "EXCHANGE TABLES t AND u", object: "t", want: []string{"'${B}'"}, unwanted: []string{"${A}"}},
		{name: "create as a templated table", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "CREATE TABLE IF NOT EXISTS t2 AS t", object: "t2", want: []string{"${A}"}},
		{name: "detach and attach a templated table", schema: map[string]string{"t": tbl("t", col("${A}"), "")},
			migration: "DETACH TABLE t;\nATTACH TABLE t", object: "t", want: []string{"'${A}'"}},
		// Values.
		{name: "full create: a value also a literal elsewhere",
			schema:    map[string]string{"t": tbl("t", col("-"), "")},
			migration: re("t", tbl("t", col("${A}")+", e String DEFAULT 'x', f String DEFAULT '${B}'", "")),
			object:    "t", want: []string{"c String DEFAULT '${A}'", "e String DEFAULT 'x'", "f String DEFAULT '${B}'"}},
		{name: "a value with a quote", schema: map[string]string{"t": tbl("t", col("-"), "")},
			migration: re("t", tbl("t", col("${Q}"), "")), object: "t", want: []string{"'${Q}'"},
			run: engine.Vars{"Q": "it's"}, alt: engine.Vars{"Q": "o'k"}},
		{name: "a setting written as a string literal", schema: map[string]string{"t": tbl("t", "", setting("'${N}'"))},
			migration: "ALTER TABLE t MODIFY SETTING parts_to_throw_insert = ${M}", object: "t",
			want: []string{"${M}"}, unwanted: []string{"${N}"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			outcome, detail := researchRun(t, env, c)
			t.Logf("RESULT|%s|%s|%s", c.name, outcome, strings.ReplaceAll(detail, "\n", " ⏎ "))
		})
	}
}

// researchRun runs one case and classifies it.
func researchRun(t *testing.T, env chtest.Env, c researchCase) (string, string) {
	t.Helper()
	ctx := t.Context()
	run := engine.Vars{"A": "x", "B": "x", "N": "300", "M": "300", "P": "", "PW": "secret", "CH_DB": "unused"}
	alt := engine.Vars{"A": "y", "B": "z", "N": "400", "M": "500", "P": "stg_", "PW": "other", "CH_DB": "unused"}
	maps.Copy(run, c.run)
	maps.Copy(alt, c.alt)
	newEngine := func(db *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
		eng, err := engine.New(db, fsys, engine.WithAppliedBy("test"), scratchDatabases(t, env),
			engine.WithVars(maps.Clone(vars)), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
		if err != nil {
			t.Fatal(err)
		}

		return eng
	}
	fsys := fstest.MapFS{"m/migrations/20260101000000_init.sql": file("SELECT 1")}
	for name, sql := range c.schema {
		fsys["m/schema/"+name+".sql"] = file(sql + ";\n")
	}
	first, err := one(newEngine(chtest.Database(t, env), fsys, run).RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	base := withDump(fsys, first)
	head := maps.Clone(base)
	head["m/migrations/20260102000000_case.sql"] = file(c.migration + ";\n")
	got, err := one(newEngine(chtest.Database(t, env), head, run).RefreshSchemas(ctx, engine.BaseFS(base),
		engine.Modules("m")))
	if err != nil {
		return "refused", err.Error()
	}
	var content string
	for _, f := range got.Files {
		if f.Object == c.object {
			content = string(f.Content)
		}
	}
	t.Logf("LOCK|%s|%s", c.name, got.Lock.Objects[c.object].DDL)
	result := withDump(head, got)
	ddl := func(db *sql.DB) string {
		own := regexp.MustCompile(` UUID '[0-9a-f-]+'|["` + "`" + `]?` + regexp.QuoteMeta(dbName(t, db)) + `["` + "`" + `]?\.`)

		return own.ReplaceAllString(strings.Join(chtest.Strings(t, db, "SELECT create_table_query FROM system.tables "+
			"WHERE database = currentDatabase() AND name NOT LIKE 'modhouse%' ORDER BY name"), "\n"), "")
	}
	up := chtest.Database(t, env)
	if _, err := newEngine(up, base, alt).Install(ctx); err != nil {
		return "error", "upgrade, base: " + err.Error()
	}
	if _, err := newEngine(up, result, alt).Install(ctx); err != nil {
		return "error", "upgrade: " + err.Error()
	}
	fresh := chtest.Database(t, env)
	if _, err := newEngine(fresh, result, alt).Install(ctx); err != nil {
		return "silent", "fresh install with other values fails: " + err.Error() + "; file: " + content
	}
	if u, f := ddl(up), ddl(fresh); u != f {
		return "silent", fmt.Sprintf("upgrade %q, fresh %q; file: %s", u, f, content)
	}
	if err := newEngine(fresh, result, alt).CheckSchemaLock(ctx); err != nil {
		return "lock", "schema.lock with other values: " + err.Error()
	}
	var miss []string
	for _, w := range c.want {
		if !strings.Contains(content, w) {
			miss = append(miss, "without "+w)
		}
	}
	for _, u := range c.unwanted {
		if strings.Contains(content, u) {
			miss = append(miss, "with "+u)
		}
	}
	if len(miss) > 0 {
		return "file", strings.Join(miss, ", ") + "; file: " + content
	}
	again, err := one(newEngine(chtest.Database(t, env), result, run).RefreshSchemas(ctx, engine.BaseFS(result),
		engine.Modules("m")))
	if err != nil {
		return "unstable", "second refresh: " + err.Error()
	}
	for _, f := range again.Files {
		if !f.Verbatim {
			return "unstable", "second refresh rewrites " + f.Path + ": " + string(f.Content)
		}
	}

	return "ok", content
}
