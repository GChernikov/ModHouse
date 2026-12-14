//go:build integration

package engine_test

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/envsub"
)

// paramsCase is one migration of an object with placeholders (TestRefreshParams).
type paramsCase struct {
	name      string
	schema    map[string]string // schema files of the base, by object
	migration string
	object    string // the object whose file is checked
	want      []string
	wantLock  []string // exact author spelling retained in the lock
	unwanted  []string
	refused   bool        // refresh must refuse the migration
	run, alt  engine.Vars // override the defaults
}

// TestRefreshParams (docs/DESIGN.md, "Schema refresh"): a migration of an object with
// placeholders while the values of the refresh hide the change (two variables of one
// value, a variable equal to a literal, a value the server normalises or hides). Each
// case ends as written: refused, or right — the file holds what the migration means, a
// fresh install of it with other values equals the upgrade with them, schema.lock
// matches that install, and a second refresh keeps every file verbatim. A case silently
// wrong (the fresh install differs from the upgrade) fails. The matrix of the research
// of 2026-12 (32 cases), its counterexamples and the cases of the review.
func TestRefreshParams(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	tbl := func(name, cols, tail string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + "@on (id UInt64" + cols + ") ENGINE = MergeTree ORDER BY id" + tail
	}
	setting := func(v string) string { return " SETTINGS parts_to_throw_insert = " + v }
	re := func(name, create string) string { return "DROP TABLE IF EXISTS " + name + "@on SYNC;\n" + create }
	kafka := func(name, settings string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + "@on (s String) ENGINE = Kafka SETTINGS kafka_broker_list = " +
			"'localhost:1', kafka_topic_list = 't', kafka_group_name = 'g', kafka_format = 'JSONEachRow'" + settings
	}
	sasl := func(password string) string {
		return ", kafka_sasl_mechanism = 'PLAIN', kafka_sasl_username = 'u', kafka_sasl_password = " + password +
			", kafka_security_protocol = 'sasl_plaintext'"
	}
	queue := func(broker, topic, group string) string {
		return "CREATE TABLE IF NOT EXISTS q@on (s String) ENGINE = Kafka SETTINGS kafka_broker_list = '" + broker +
			"', kafka_topic_list = '" + topic + "', kafka_group_name = '" + group + "', kafka_format = 'JSONEachRow'"
	}
	ttl := func(n string) string {
		return ", d Date) ENGINE = MergeTree ORDER BY id TTL d + INTERVAL " + n + " DAY"
	}
	ttlTable := func(n string) string { return "CREATE TABLE IF NOT EXISTS t@on (id UInt64" + ttl(n) }
	permanently := "" // a Replicated database refuses a plain DETACH (code 80)
	if env.IsReplicated() {
		permanently = " PERMANENTLY"
	}
	cases := []paramsCase{
		// A full CREATE of a migration.
		{
			name:   "create: a literal setting to a placeholder of an equal value",
			schema: map[string]string{"t": tbl("t", "", setting("300"))}, migration: re("t", tbl("t", "", setting("${N}"))),
			object: "t", want: []string{"= ${N}"},
		},
		{
			name:   "create: a placeholder to another of an equal value",
			schema: map[string]string{"t": tbl("t", "", setting("${N}"))}, migration: re("t", tbl("t", "", setting("${M}"))),
			object: "t", want: []string{"${M}"}, unwanted: []string{"${N}"},
		},
		{
			name:   "create: a placeholder to an equal literal",
			schema: map[string]string{"t": tbl("t", "", setting("${N}"))}, migration: re("t", tbl("t", "", setting("300"))),
			object: "t", want: []string{"= 300"}, unwanted: []string{"${N}"},
		},
		{
			name:      "create or replace: a placeholder to another",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE OR REPLACE TABLE t@on (id UInt64) ENGINE = MergeTree ORDER BY id" + setting("${M}"),
			object:    "t", want: []string{"${M}"}, unwanted: []string{"${N}"},
		},
		{
			name:      "create-only setting survives alter",
			schema:    map[string]string{"t": tbl("t", "", " SETTINGS max_threads = ${N}")},
			migration: "ALTER TABLE t@on ADD COLUMN c UInt8", object: "t",
			want: []string{"max_threads = ${N}"}, run: engine.Vars{"N": "1"}, alt: engine.Vars{"N": "2"},
		},
		{
			name:      "required create-only setting survives alter",
			schema:    map[string]string{"t": tbl("t", ", x LowCardinality(UInt8)", " SETTINGS allow_suspicious_low_cardinality_types = ${N}")},
			migration: "ALTER TABLE t@on ADD COLUMN c UInt8", object: "t",
			want: []string{"allow_suspicious_low_cardinality_types = ${N}"}, run: engine.Vars{"N": "1"}, alt: engine.Vars{"N": "1"},
		},
		// MODIFY SETTING and RESET SETTING.
		{
			name:      "alter setting: a placeholder to another of an equal value",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = ${M}", object: "t",
			want: []string{"${M}"}, unwanted: []string{"${N}"},
		},
		{
			name:      "alter setting: a placeholder to an equal literal",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = 300", object: "t",
			want: []string{"= 300"}, unwanted: []string{"${N}"},
		},
		{
			name:      "alter setting: a placeholder to a signed literal",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = +300", object: "t",
			want: []string{"= 300"}, unwanted: []string{"${N}"},
		},
		{
			name: "alter setting: reset", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on RESET SETTING parts_to_throw_insert", object: "t",
			unwanted: []string{"${N}", "parts_to_throw_insert"},
		},
		{
			name: "alter setting: three ALTERs of one setting", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = ${M};\n" +
				"ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = 300", object: "t",
			want: []string{"= 300"}, unwanted: []string{"${N}", "${M}"},
		},
		{
			name:   "alter setting: a column and two settings in one ALTER",
			schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8, " +
				"MODIFY SETTING max_suspicious_broken_parts = ${M}, parts_to_throw_insert = 300", object: "t",
			want:     []string{"max_suspicious_broken_parts = ${M}", "parts_to_throw_insert = 300", "`v` UInt8"},
			unwanted: []string{"${N}"},
		},
		{
			name:      "alter setting: a setting written as a string literal",
			schema:    map[string]string{"t": tbl("t", "", setting("'${N}'"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = ${M}", object: "t",
			want: []string{"${M}"}, unwanted: []string{"${N}"},
		},
		{
			name:      "a column added, a setting with a placeholder kept",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8", object: "t", want: []string{"${N}", "`v` UInt8"},
		},
		{
			name:   "a column added after a literal was written over a placeholder",
			schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = 300;\n" +
				"ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8", object: "t",
			want: []string{"= 300"}, unwanted: []string{"${N}"},
		},
		{
			name:      "a setting the server normalises, the object touched",
			schema:    map[string]string{"t": tbl("t", "", " SETTINGS ratio_of_defaults_for_sparse_serialization = ${R}")},
			migration: "ALTER TABLE t@on MODIFY COMMENT 'touched'", object: "t", want: []string{"${R}"},
			run: engine.Vars{"R": "0.950"}, alt: engine.Vars{"R": "0.9"},
		},
		{
			name: "create: a setting the server normalises", schema: map[string]string{"t": tbl("t", "", "")},
			migration: re("t", tbl("t", "", " SETTINGS ratio_of_defaults_for_sparse_serialization = ${R}")), object: "t",
			want: []string{"${R}"}, run: engine.Vars{"R": "0.950"}, alt: engine.Vars{"R": "0.9"},
		},
		{
			name:      "refused: substitution adds a setting",
			schema:    map[string]string{"t": tbl("t", "", setting("300"))},
			migration: "ALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = ${N}",
			object:    "t", refused: true,
			run: engine.Vars{"N": "300, max_parts_in_total = 1000"},
			alt: engine.Vars{"N": "400, max_parts_in_total = 2000"},
		},
		// The TTL.
		{
			name: "create: a placeholder in the TTL (code)", schema: map[string]string{"t": ttlTable("30")},
			migration: re("t", ttlTable("${N}")), object: "t", want: []string{"INTERVAL ${N} DAY"}, wantLock: []string{"INTERVAL ${N} DAY"},
		},
		{
			name: "alter ttl: a literal to a placeholder", schema: map[string]string{"t": ttlTable("30")},
			migration: "ALTER TABLE t@on MODIFY TTL d + INTERVAL ${N} DAY", object: "t", want: []string{"${N}"}, wantLock: []string{"INTERVAL ${N} DAY"},
		},
		{
			name: "alter ttl: a placeholder to another of an equal value", schema: map[string]string{"t": ttlTable("${N}")},
			migration: "ALTER TABLE t@on MODIFY TTL d + INTERVAL ${M} DAY", object: "t",
			want: []string{"${M}"}, unwanted: []string{"${N}"}, wantLock: []string{"INTERVAL ${M} DAY"},
		},
		{
			name: "alter ttl: remove", schema: map[string]string{"t": ttlTable("${N}")},
			migration: "ALTER TABLE t@on REMOVE TTL", object: "t", unwanted: []string{"${N}", "TTL"},
		},
		{
			name: "alter ttl: a column of another type, the TTL kept", schema: map[string]string{"t": ttlTable("${N}")},
			migration: "ALTER TABLE t@on ADD COLUMN IF NOT EXISTS x UInt8;\nALTER TABLE t@on MODIFY COLUMN x UInt16",
			object:    "t", want: []string{"${N}", "`x` UInt16"},
		},
		{
			name: "alter ttl: a rename of its column", schema: map[string]string{"t": ttlTable("${N}")},
			migration: "ALTER TABLE t@on RENAME COLUMN d TO d2", object: "t", refused: true,
		},
		{
			name: "alter ttl: a rename of its column, the TTL written again", schema: map[string]string{"t": ttlTable("${N}")},
			migration: "ALTER TABLE t@on RENAME COLUMN d TO d2;\nALTER TABLE t@on MODIFY TTL d2 + INTERVAL ${N} DAY",
			object:    "t", want: []string{"d2 + INTERVAL ${N} DAY"},
		},
		// A value the server hides.
		{
			name:      "kafka: a hidden password, another part changed",
			schema:    map[string]string{"k": kafka("k", sasl("'${PW}'"))},
			migration: "ALTER TABLE k@on MODIFY COMMENT 'paused'", object: "k",
			want: []string{"'${PW}'"}, unwanted: []string{"[HIDDEN]"},
		},
		{
			name:      "kafka: a hidden password written as a value, another part changed",
			schema:    map[string]string{"k": kafka("k", sasl("'secret'"))},
			migration: "ALTER TABLE k@on MODIFY COMMENT 'paused'", object: "k", refused: true,
		},
		{
			name:      "kafka: a literal like a marker next to a placeholder",
			schema:    map[string]string{"k": kafka("k", ", kafka_client_id = 'modhouse_placeholder_0', kafka_skip_broken_messages = ${N}")},
			migration: "ALTER TABLE k@on MODIFY COMMENT 'x'", object: "k",
			want: []string{"kafka_client_id = 'modhouse_placeholder_0'", "kafka_skip_broken_messages = ${N}"},
		},
		{
			name: "kafka: a value with a quote", schema: map[string]string{"k": kafka("k", ", kafka_client_id = '${Q}'")},
			migration: "ALTER TABLE k@on MODIFY COMMENT 'x'", object: "k", want: []string{"'${Q}'"},
			run: engine.Vars{"Q": "it's"}, alt: engine.Vars{"Q": `o'k\`},
		},
		// A prefix in an expression: the DDL of the server shows the joined value only, which
		// ${TOPIC} and the literal give as well.
		{
			name: "kafka: a new table with a prefix of its topic", schema: map[string]string{"t": tbl("t", "", "")},
			migration: queue("${BROKERS}", "${PREFIX}payments", "${GROUP}"), object: "q",
			want:     []string{"'${BROKERS}'", "'${PREFIX}payments'", "'${GROUP}'"},
			wantLock: []string{"'${BROKERS}'", "'${PREFIX}payments'", "'${GROUP}'"}, unwanted: []string{"${TOPIC}"},
			run: engine.Vars{"BROKERS": "localhost:1", "PREFIX": "dev_", "GROUP": "g", "TOPIC": "dev_payments"},
			alt: engine.Vars{"BROKERS": "localhost:2", "PREFIX": "stage_", "GROUP": "h", "TOPIC": "other"},
		},
		{
			name:      "kafka: a prefix of the topic to a variable of an equal value",
			schema:    map[string]string{"q": queue("${BROKERS}", "${PREFIX}payments", "g")},
			migration: "DROP TABLE IF EXISTS q@on SYNC;\n" + queue("${BROKERS}", "${TOPIC}", "g"), object: "q",
			want: []string{"'${TOPIC}'"}, wantLock: []string{"'${TOPIC}'"}, unwanted: []string{"${PREFIX}"},
			run: engine.Vars{"BROKERS": "localhost:1", "PREFIX": "dev_", "TOPIC": "dev_payments"},
			alt: engine.Vars{"BROKERS": "localhost:2", "PREFIX": "stage_", "TOPIC": "other"},
		},
		{
			name:      "kafka: literals stay literals, the object written again by the server",
			schema:    map[string]string{"q": queue("localhost:1", "dev_payments", "g")},
			migration: "ALTER TABLE q@on MODIFY COMMENT 'paused'", object: "q",
			want:     []string{"'localhost:1'", "'dev_payments'", "'g'", "'paused'"},
			unwanted: []string{"${"},
			run:      engine.Vars{"BROKERS": "localhost:1"}, alt: engine.Vars{"BROKERS": "localhost:2"},
		},
		// Moves.
		{
			name: "rename a table with a placeholder", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "RENAME TABLE t TO t2@on", object: "t2", want: []string{"${N}"},
		},
		{
			name:      "exchange two tables with placeholders of an equal value",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}")), "u": tbl("u", "", setting("${M}"))},
			migration: "EXCHANGE TABLES t AND u@on", object: "t", want: []string{"${M}"}, unwanted: []string{"${N}"},
		},
		{
			name: "create as a table with a placeholder", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t", object: "t2", want: []string{"= ${N}"},
		},
		{
			name:      "copy snapshots source setting before it changes",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t;\nALTER TABLE t@on MODIFY SETTING parts_to_throw_insert = ${M}",
			object:    "t2", want: []string{"= ${N}"}, unwanted: []string{"${M}"},
		},
		{
			name: "copy with inherited ttl", schema: map[string]string{"t": ttlTable("${N}")},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t",
			object:    "t2", want: []string{"INTERVAL ${N} DAY"},
		},
		{
			name:   "copy of stale ttl after source is dropped",
			schema: map[string]string{"t": ttlTable("${N}")},
			migration: "ALTER TABLE t@on RENAME COLUMN d TO d2;\nCREATE TABLE IF NOT EXISTS t2@on AS t;\n" +
				"DROP TABLE IF EXISTS t@on SYNC",
			object: "t2", refused: true,
		},
		{
			name:      "create as with explicit engine and a setting equal to the source variable",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t ENGINE = MergeTree ORDER BY id" + setting("300"),
			object:    "t2", want: []string{"= 300"}, unwanted: []string{"${N}"},
		},
		{
			name:      "create as with explicit engine and no inherited ttl",
			schema:    map[string]string{"t": ttlTable("${N}")},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t ENGINE = MergeTree ORDER BY id",
			object:    "t2", unwanted: []string{"${N}", "TTL"},
		},
		{
			name:      "copy with inherited setting overwritten by an equal literal",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t;\nALTER TABLE t2@on MODIFY SETTING parts_to_throw_insert = 300",
			object:    "t2", want: []string{"= 300"}, unwanted: []string{"${N}"},
		},
		{
			name:      "copy with a new parameterized setting",
			schema:    map[string]string{"t": tbl("t", "", setting("300"))},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t;\nALTER TABLE t2@on MODIFY SETTING parts_to_throw_insert = ${N}",
			object:    "t2", want: []string{"= ${N}"},
		},
		{
			name:      "copy with inherited setting reset",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS t2@on AS t;\nALTER TABLE t2@on RESET SETTING parts_to_throw_insert",
			object:    "t2", unwanted: []string{"${N}", "parts_to_throw_insert"},
		},
		{
			name:      "create as through a copy of a table with a placeholder",
			schema:    map[string]string{"t": tbl("t", "", setting("300")), "peer": tbl("peer", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS mid@on AS peer;\nDROP TABLE IF EXISTS t@on SYNC;\nCREATE TABLE IF NOT EXISTS t@on AS mid",
			object:    "t", want: []string{"= ${N}"},
		},
		{
			name:   "create as through a dropped intermediate copy",
			schema: map[string]string{"peer": tbl("peer", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS mid@on AS peer;\nCREATE TABLE IF NOT EXISTS t2@on AS mid;\n" +
				"DROP TABLE IF EXISTS mid@on SYNC",
			object: "t2", want: []string{"= ${N}"},
		},
		{
			name:      "dropped and created again as a copy of a table without placeholders",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}")), "u": tbl("u", "", setting("400"))},
			migration: "DROP TABLE IF EXISTS t@on SYNC;\nCREATE TABLE IF NOT EXISTS t@on AS u",
			object:    "t", want: []string{"= 400"}, unwanted: []string{"${N}"},
		},
		{
			name:      "replace table as a table with a placeholder",
			schema:    map[string]string{"t": tbl("t", "", setting("300")), "peer": tbl("peer", "", setting("${N}"))},
			migration: "REPLACE TABLE t@on AS peer", object: "t", refused: true,
		},
		{
			name:      "kafka: created again with another password written as a value",
			schema:    map[string]string{"k": kafka("k", sasl("'old'"))},
			migration: re("k", kafka("k", sasl("'new'"))), object: "k", want: []string{"'new'"}, unwanted: []string{"'old'"},
		},
		{
			name:      "alter setting: a placeholder to true",
			schema:    map[string]string{"t": tbl("t", "", " SETTINGS ttl_only_drop_parts = ${B1}")},
			migration: "ALTER TABLE t@on MODIFY SETTING ttl_only_drop_parts = true", object: "t",
			want: []string{"ttl_only_drop_parts = true"}, unwanted: []string{"${B1}"},
			run: engine.Vars{"B1": "1"}, alt: engine.Vars{"B1": "0"},
		},
		{
			name: "detach and attach a table with a placeholder", schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "DETACH TABLE t@on" + permanently + ";\nATTACH TABLE t@on", object: "t", want: []string{"${N}"},
		},
		// Places refresh does not write back: refused before anything is installed.
		{
			name: "refused: a placeholder in a default", schema: map[string]string{"t": tbl("t", ", c String", "")},
			migration: "ALTER TABLE t@on MODIFY COLUMN c DEFAULT '${A}'", object: "t", refused: true,
		},
		{
			name: "refused: a placeholder in a comment", schema: map[string]string{"t": tbl("t", "", "")},
			migration: "ALTER TABLE t@on MODIFY COMMENT '${A}'", object: "t", refused: true,
		},
		{
			name:      "refused: a placeholder in the query of a materialized view",
			schema:    map[string]string{"src": tbl("src", "", ""), "dst": tbl("dst", ", s String", "")},
			migration: "CREATE MATERIALIZED VIEW IF NOT EXISTS mv@on TO dst AS SELECT id, '${A}' AS s FROM src",
			object:    "mv", refused: true,
		},
		{
			name: "refused: a placeholder in the query of a dictionary", schema: map[string]string{"t": tbl("t", "", "")},
			migration: "CREATE DICTIONARY IF NOT EXISTS d@on (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(" +
				"USER 'default' PASSWORD '${CH_PASSWORD}' QUERY 'SELECT id FROM t WHERE id != ${N}')) LIFETIME(0) LAYOUT(FLAT())",
			object: "d", refused: true,
		},
	}
	if !env.IsCluster() && !env.IsReplicated() {
		cases = append(cases, paramsCase{
			name:      "clone as inherits a parameterized setting",
			schema:    map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "CREATE TABLE IF NOT EXISTS t2 CLONE AS t",
			object:    "t2", want: []string{"parts_to_throw_insert = ${N}"},
		}, paramsCase{
			name:   "conditional no-op DDL preserves detached metadata",
			schema: map[string]string{"t": tbl("t", "", setting("${N}"))},
			migration: "DETACH TABLE t; DETACH TABLE IF EXISTS t; DROP TABLE IF EXISTS t; " +
				"ATTACH TABLE t; ALTER TABLE t ADD COLUMN c UInt8",
			object: "t", want: []string{"parts_to_throw_insert = ${N}", "`c` UInt8"},
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			outcome, detail := paramsRun(t, env, c)
			if want := map[bool]string{true: "refused", false: "ok"}[c.refused]; outcome != want {
				t.Errorf("%s, want %s: %s", outcome, want, detail)
			}
		})
		if env.IsCluster() || env.IsReplicated() {
			continue // the import replays the same statements; one server is enough
		}
		t.Run("import/"+c.name, func(t *testing.T) {
			t.Parallel()
			if lost := paramsImport(t, env, c); lost != "" {
				t.Error(lost)
			}
		})
	}
}

// paramsImport runs a case as a takeover: the base has no module yet (no schema.lock),
// the schema files of the case are the author's schema/, and the migrations replay
// their CREATE (tables first) and the migration of the case. Refresh either refuses or
// keeps every placeholder of each schema file in the file it writes of that object:
// never a value where the author wrote a placeholder (provenance.lost). It returns what
// was lost, "" when nothing was.
func paramsImport(t *testing.T, env chtest.Env, c paramsCase) string {
	t.Helper()
	vars := engine.Vars{
		"A": "x", "B": "x", "N": "300", "M": "300", "P": "", "PW": "secret", "CH_DB": "unused",
		"CH_PASSWORD": "modhouse",
	}
	maps.Copy(vars, c.run)
	var tables, others []string
	head := fstest.MapFS{}
	for _, name := range slices.Sorted(maps.Keys(c.schema)) {
		s := env.SQL(c.schema[name])
		head["m/schema/"+name+".sql"] = file(s + ";\n")
		if strings.HasPrefix(s, "CREATE TABLE") {
			tables = append(tables, s)
		} else {
			others = append(others, s)
		}
	}
	head["m/migrations/20260101000000_init.sql"] = file(strings.Join(append(append(tables, others...), "SELECT 1"),
		";\n") + ";\n")
	head["m/migrations/20260102000000_case.sql"] = file(env.SQL(c.migration) + ";\n")
	eng := testEngine(t, env, chtest.Database(t, env), head, engine.WithVars(vars),
		engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	got, err := one(eng.RefreshSchemas(t.Context(), engine.BaseFS(fstest.MapFS{"m/migrations/.keep": file("")}),
		engine.Modules("m")))
	if err != nil {
		return ""
	}
	var lost []string
	for _, f := range got.Files {
		schema, ok := c.schema[f.Object]
		if !ok {
			continue
		}
		for _, p := range envsub.Scan(schema) {
			if !strings.Contains(string(f.Content), p.Text()) {
				lost = append(lost, f.Object+" without "+p.Text()+": "+string(f.Content))
			}
		}
	}

	return strings.Join(lost, "; ")
}

// paramsRun runs one case and tells how it ended: ok, refused, values (a refresh with
// other values writes otherwise), silent (a fresh install with other values differs
// from the upgrade with them), lock, file, unstable, error.
func paramsRun(t *testing.T, env chtest.Env, c paramsCase) (string, string) {
	t.Helper()
	ctx := t.Context()
	run := engine.Vars{
		"A": "x", "B": "x", "N": "300", "M": "300", "P": "", "PW": "secret", "CH_DB": "unused",
		"CH_PASSWORD": "modhouse",
	}
	alt := engine.Vars{
		"A": "y", "B": "z", "N": "400", "M": "500", "P": "stg_", "PW": "other", "CH_DB": "unused",
		"CH_PASSWORD": "modhouse",
	}
	maps.Copy(run, c.run)
	maps.Copy(alt, c.alt)
	newEngine := func(db *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
		return testEngine(t, env, db, fsys, engine.WithVars(maps.Clone(vars)),
			engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	fsys := fstest.MapFS{"m/migrations/20260101000000_init.sql": file("SELECT 1")}
	for name, s := range c.schema {
		fsys["m/schema/"+name+".sql"] = file(env.SQL(s) + ";\n")
	}
	first, err := one(newEngine(chtest.Database(t, env), fsys, run).RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatalf("base: %v", err)
	}
	base := withDump(fsys, first)
	head := maps.Clone(base)
	head["m/migrations/20260102000000_case.sql"] = file(env.SQL(c.migration) + ";\n")
	got, err := one(newEngine(chtest.Database(t, env), head, run).RefreshSchemas(ctx, engine.BaseFS(base),
		engine.Modules("m")))
	// The values tell nothing: the same refresh with other values writes the same bytes,
	// or refuses as well.
	other, oerr := one(newEngine(chtest.Database(t, env), head, alt).RefreshSchemas(ctx, engine.BaseFS(base),
		engine.Modules("m")))
	switch {
	case (err == nil) != (oerr == nil):
		return "values", fmt.Sprintf("with the values of the refresh: %v; with others: %v", err, oerr)
	case err != nil:
		return "refused", err.Error()
	case dumpText(got) != dumpText(other):
		return "values", "other values write otherwise:\n" + dumpText(got) + "\n---\n" + dumpText(other)
	}
	var content string
	for _, f := range got.Files {
		if f.Object == c.object {
			content = string(f.Content)
		}
	}
	result := withDump(head, got)
	ddl := func(db *sql.DB) string {
		own := regexp.MustCompile(` UUID '[0-9a-f-]+'|["` + "`" + `]?` + regexp.QuoteMeta(dbName(t, db)) + `["` + "`" + `]?\.`)

		return own.ReplaceAllString(strings.Join(chtest.Strings(t, db, "SELECT create_table_query FROM system.tables "+
			"WHERE database = currentDatabase() AND name NOT LIKE 'modhouse%' ORDER BY name"), "\n"), "")
	}
	up := chtest.Database(t, env)
	if _, err := newEngine(up, base, alt).Install(ctx); err != nil {
		return "error", "upgrade, the base: " + err.Error()
	}
	if _, err := newEngine(up, result, alt).Install(ctx); err != nil {
		return "error", "upgrade: " + err.Error()
	}
	fresh := chtest.Database(t, env)
	if _, err := newEngine(fresh, result, alt).Install(ctx); err != nil {
		return "silent", "a fresh install with other values fails: " + err.Error() + "; file: " + content
	}
	if u, f := ddl(up), ddl(fresh); u != f {
		return "silent", fmt.Sprintf("upgrade %q, fresh %q; file: %s", u, f, content)
	}
	if err := newEngine(fresh, result, alt).CheckSchemaLock(ctx); err != nil {
		return "lock", "schema.lock with other values: " + err.Error()
	}
	for _, w := range c.wantLock {
		if lock := got.Lock.Objects[c.object].DDL; !strings.Contains(lock, w) {
			return "lock", "lock without " + w + ": " + lock
		}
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
		return "unstable", "a second refresh: " + err.Error()
	}
	for _, f := range again.Files {
		if !f.Verbatim {
			return "unstable", "a second refresh rewrites " + f.Path + ": " + string(f.Content)
		}
	}

	return "ok", content
}

// TestRefreshKeepsSchemaPlaceholders: schema/ taken over by a dump holds a placeholder the
// author chose (a portable dump), and a refresh from a base without schema.lock replays
// the old migrations, which write the literal: refused at the statement, not written
// over. From the commit of schema/ as the base, nothing is replayed.
func TestRefreshKeepsSchemaPlaceholders(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	queue := func(broker string) string {
		return env.SQL("CREATE TABLE IF NOT EXISTS q@on (s String) ENGINE = Kafka SETTINGS kafka_broker_list = " + broker +
			", kafka_topic_list = 't', kafka_group_name = 'g', kafka_format = 'JSONEachRow'")
	}
	head := fstest.MapFS{
		"m/migrations/20260101000000_q.sql": file(queue("'kafka:9092'") + ";\n"),
		"m/schema/q.sql":                    file(queue("'${Q_KAFKA_BROKER_LIST}'") + ";\n"),
	}
	eng := testEngine(t, env, chtest.Database(t, env), head,
		engine.WithVars(engine.Vars{"Q_KAFKA_BROKER_LIST": "kafka:9092", "CH_DB": "unused"}),
		engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	_, err := one(eng.RefreshSchemas(t.Context(), engine.BaseFS(fstest.MapFS{"m/migrations/.keep": file("")}),
		engine.Modules("m")))
	var pe *engine.ProvenanceError
	if !errors.As(err, &pe) || len(pe.Problems) != 1 || !strings.Contains(pe.Problems[0].Reason, "schema/ holds") ||
		pe.Problems[0].Path != "m/migrations/20260101000000_q.sql" {
		t.Fatalf("want a conflict at the migration, got %v", err)
	}

	// A copy (CREATE … AS) has no place to write the placeholder: the server's value would
	// replace the one of schema/.
	copied := fstest.MapFS{
		"m/migrations/20260101000000_t.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS src@on (id UInt64) ENGINE = "+
			"MergeTree ORDER BY id SETTINGS parts_to_throw_insert = 300;\nCREATE TABLE IF NOT EXISTS derived@on AS src") +
			";\n"),
		"m/schema/src.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS src@on (id UInt64) ENGINE = MergeTree ORDER BY "+
			"id SETTINGS parts_to_throw_insert = 300") + ";\n"),
		"m/schema/derived.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS derived@on (id UInt64) ENGINE = MergeTree "+
			"ORDER BY id SETTINGS parts_to_throw_insert = ${N}") + ";\n"),
	}
	eng = testEngine(t, env, chtest.Database(t, env), copied,
		engine.WithVars(engine.Vars{"N": "300", "CH_DB": "unused"}), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	_, err = one(eng.RefreshSchemas(t.Context(), engine.BaseFS(fstest.MapFS{"m/migrations/.keep": file("")}),
		engine.Modules("m")))
	if !errors.As(err, &pe) || len(pe.Problems) != 1 || pe.Problems[0].Object != "derived" ||
		!strings.Contains(pe.Problems[0].Reason, "schema/ holds ${N}") {
		t.Fatalf("want derived refused, got %v", err)
	}
}

// dumpText is the files and the lock entries a refresh wrote, in order.
func dumpText(d *engine.Dump) string {
	var b strings.Builder
	for _, f := range d.Files {
		b.WriteString(f.Path + ":\n" + string(f.Content))
	}
	for _, name := range slices.Sorted(maps.Keys(d.Lock.Objects)) {
		b.WriteString(name + ": " + d.Lock.Objects[name].DDL + "\n")
	}

	return b.String()
}
