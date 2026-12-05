//go:build integration

package engine_test

import (
	"database/sql"
	"maps"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestRefreshParametrisationEdges: the follow-up cases of the parametrisation of an
// object whose values do not change. Each case: a base (schema files and their lock),
// one migration, a refresh with the values of run; the file must hold want and not
// unwanted, and a fresh install of the result with the values of alt must equal the
// upgrade of the base with them.
func TestRefreshParametrisationEdges(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single only")
	}
	run := engine.Vars{"A": "x", "B": "x", "N": "30", "PW2": "modhouse", "CH_PASSWORD": "modhouse"}
	alt := engine.Vars{"A": "y", "B": "z", "N": "60", "PW2": "modhouse", "CH_PASSWORD": "modhouse"}
	type edge struct {
		name, object   string
		schema         string
		other          map[string]string // schema files of other objects, by name
		migration      string
		want, unwanted []string
		verbatim       bool
	}
	// An ALTER that replaces a placeholder with a literal of the same value (MODIFY
	// COLUMN, COMMENT, SETTING) keeps the old file: a limitation (SCHEMA_REFRESH.md, "An
	// unchanged object"), not a case here.
	cases := []edge{{
		name: "ADD COLUMN IF NOT EXISTS of an existing column", object: "t",
		schema:    "CREATE TABLE IF NOT EXISTS t (id UInt64, c String DEFAULT '${A}') ENGINE = MergeTree ORDER BY id",
		migration: "ALTER TABLE t ADD COLUMN IF NOT EXISTS c String DEFAULT '${B}'",
		want:      []string{"DEFAULT '${A}'"}, unwanted: []string{"${B}"}, verbatim: true,
	}, {
		name: "MV paused and resumed", object: "mv",
		other: map[string]string{
			"src": "CREATE TABLE IF NOT EXISTS src (id UInt64) ENGINE = MergeTree ORDER BY id",
			"dst": "CREATE TABLE IF NOT EXISTS dst (id UInt64, s String) ENGINE = MergeTree ORDER BY id",
		},
		schema:    "CREATE MATERIALIZED VIEW IF NOT EXISTS mv TO dst AS SELECT id, '${A}' AS s FROM src",
		migration: "DETACH TABLE mv;\nATTACH TABLE mv",
		want:      []string{"'${A}'"}, verbatim: true,
	}, {
		name: "dictionary redefined with another password placeholder", object: "d",
		schema: "CREATE DICTIONARY IF NOT EXISTS d (id UInt64) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD '${CH_PASSWORD}' QUERY 'SELECT 1 AS id')) LIFETIME(0) LAYOUT(FLAT())",
		migration: "DROP DICTIONARY IF EXISTS d;\nCREATE DICTIONARY IF NOT EXISTS d (id UInt64) PRIMARY KEY id " +
			"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${PW2}' QUERY 'SELECT 1 AS id')) LIFETIME(0) LAYOUT(FLAT())",
		want: []string{"PASSWORD '${PW2}'"}, unwanted: []string{"${CH_PASSWORD}"},
	}, {
		name: "full CREATE: a literal of an INTERVAL to a placeholder", object: "t",
		schema: "CREATE TABLE IF NOT EXISTS t (id UInt64, d Date) ENGINE = MergeTree ORDER BY id " +
			"TTL d + INTERVAL 30 DAY",
		migration: "DROP TABLE IF EXISTS t SYNC;\nCREATE TABLE IF NOT EXISTS t (id UInt64, d Date) ENGINE = MergeTree " +
			"ORDER BY id TTL d + INTERVAL ${N} DAY",
		want: []string{"INTERVAL ${N} DAY"},
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			newEngine := func(db *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
				eng, err := engine.New(db, fsys, engine.WithAppliedBy("test"), scratchDatabases(t, env),
					engine.WithVars(maps.Clone(vars)), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
				if err != nil {
					t.Fatal(err)
				}

				return eng
			}
			fsys := fstest.MapFS{
				"m/schema/" + c.object + ".sql":        file(c.schema + ";\n"),
				"m/migrations/20260101000000_init.sql": file("SELECT 1"),
			}
			for name, sql := range c.other {
				fsys["m/schema/"+name+".sql"] = file(sql + ";\n")
			}
			first, err := one(newEngine(chtest.Database(t, env), fsys, run).RefreshSchemas(ctx, engine.Modules("m")))
			if err != nil {
				t.Fatalf("base: %v", err)
			}
			base := withDump(fsys, first)
			head := maps.Clone(base)
			head["m/migrations/20260102000000_edge.sql"] = file(c.migration + ";\n")
			got, err := one(newEngine(chtest.Database(t, env), head, run).RefreshSchemas(ctx, engine.BaseFS(base),
				engine.Modules("m")))
			if err != nil {
				t.Fatalf("refresh: %v", err)
			}
			var content string
			verbatim := false
			for _, f := range got.Files {
				if f.Object == c.object {
					content, verbatim = string(f.Content), f.Verbatim
				}
			}
			for _, w := range c.want {
				if !strings.Contains(content, w) {
					t.Errorf("file without %s", w)
				}
			}
			for _, u := range c.unwanted {
				if strings.Contains(content, u) {
					t.Errorf("file with %s", u)
				}
			}
			if verbatim != c.verbatim {
				t.Errorf("verbatim %v, want %v", verbatim, c.verbatim)
			}
			if t.Failed() {
				t.Logf("file (verbatim %v):\n%s\nlock entry:\n%s", verbatim, content, got.Lock.Objects[c.object].DDL)
			}
			// Without the database and the UUIDs, which a server config may show.
			ddl := func(db *sql.DB) string {
				own := regexp.MustCompile(` UUID '[0-9a-f-]+'|["` + "`" + `]?` + regexp.QuoteMeta(dbName(t, db)) + `["` + "`" + `]?\.`)

				return own.ReplaceAllString(strings.Join(chtest.Strings(t, db, "SELECT create_table_query FROM system.tables "+
					"WHERE database = currentDatabase() AND name NOT LIKE 'modhouse%' ORDER BY name"), "\n"), "")
			}
			up := chtest.Database(t, env)
			if _, err := newEngine(up, base, alt).Install(ctx); err != nil {
				t.Fatalf("upgrade, base: %v", err)
			}
			if _, err := newEngine(up, head, alt).Install(ctx); err != nil {
				t.Fatalf("upgrade: %v", err)
			}
			fresh := chtest.Database(t, env)
			if _, err := newEngine(fresh, withDump(head, got), alt).Install(ctx); err != nil {
				t.Fatalf("fresh install: %v", err)
			}
			if u, f := ddl(up), ddl(fresh); u != f {
				t.Errorf("with other values the upgrade:\n%s\ndiffers from a fresh install:\n%s", u, f)
			}
		})
	}
}
