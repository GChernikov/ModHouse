//go:build integration && research

package engine_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestResearchCopyStorage measures what ClickHouse actually inherits. The
// experiment deliberately uses different concrete values in two independent
// runs so equal values cannot obscure whether a property was copied.
func TestResearchCopyStorage(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single-server storage semantics")
	}
	for _, n := range []string{"300", "400"} {
		t.Run(n, func(t *testing.T) {
			db := chtest.Database(t, env)
			execOK(t, db, "CREATE TABLE src (id UInt64, d Date) ENGINE = MergeTree ORDER BY id "+
				"TTL d + INTERVAL 30 DAY SETTINGS parts_to_throw_insert = "+n)
			for _, c := range []struct {
				name, sql string
			}{
				{"plain", "CREATE TABLE plain AS src"},
				{"chain", "CREATE TABLE chain AS plain"},
				{"same_engine", "CREATE TABLE same_engine AS src ENGINE = MergeTree ORDER BY id"},
				{"other_engine", "CREATE TABLE other_engine AS src ENGINE = Memory"},
				{"explicit_setting", "CREATE TABLE explicit_setting AS src ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = 300"},
				{"reset", "CREATE TABLE reset AS src; ALTER TABLE reset RESET SETTING parts_to_throw_insert"},
				{"overwrite", "CREATE TABLE overwrite AS src; ALTER TABLE overwrite MODIFY SETTING parts_to_throw_insert = 300"},
				{"replace", "CREATE TABLE repl (id UInt64) ENGINE = Memory; REPLACE TABLE repl AS src"},
			} {
				var failed bool
				for _, q := range strings.Split(c.sql, "; ") {
					if _, err := db.ExecContext(t.Context(), q); err != nil {
						t.Logf("COPY %s %s SQL error: %v", n, c.name, err)
						failed = true
						break
					}
				}
				if failed {
					if c.name == "plain" || c.name == "chain" {
						t.Errorf("required copy %s failed", c.name)
					}
					continue
				}
				name := c.name
				if name == "replace" {
					name = "repl"
				}
				ddl := chtest.Scalar[string](t, db, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = '"+name+"'")
				t.Logf("COPY %s %s: %s", n, c.name, ddl)
				if (c.name == "plain" || c.name == "chain") && !strings.Contains(ddl, "parts_to_throw_insert = "+n) {
					t.Errorf("%s lost the inherited setting: %s", c.name, ddl)
				}
			}
		})
	}
}

// TestResearchQueryOnlySetting compares source text, server DDL and refresh.
// The setting is intentionally parameterized even though the server may omit it.
func TestResearchQueryOnlySetting(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single-server creation setting semantics")
	}
	const prefix = "CREATE TABLE IF NOT EXISTS t (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY tuple() "
	const setting = "SETTINGS allow_suspicious_low_cardinality_types = "
	db := chtest.Database(t, env)
	execOK(t, db, prefix+setting+"1")
	t.Logf("QUERY_ONLY initial: %s", chtest.Scalar[string](t, db, "SHOW CREATE TABLE t"))
	execOK(t, db, "ALTER TABLE t ADD COLUMN y UInt8")
	t.Logf("QUERY_ONLY altered: %s", chtest.Scalar[string](t, db, "SHOW CREATE TABLE t"))
	fsys := fstest.MapFS{
		"m/schema/t.sql":                       file(prefix + setting + "${ALLOW}"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	d, err := one(testEngine(t, env, chtest.Database(t, env), fsys, engine.WithVars(engine.Vars{"ALLOW": "1"})).
		RefreshSchemas(t.Context(), engine.Modules("m")))
	if err != nil {
		t.Logf("QUERY_ONLY refresh refusal: %v", err)
		return
	}
	t.Logf("QUERY_ONLY refresh lock: %s", d.Lock.Objects["t"].DDL)
	for _, f := range d.Files {
		t.Logf("QUERY_ONLY refresh file: %s", f.Content)
	}
}
