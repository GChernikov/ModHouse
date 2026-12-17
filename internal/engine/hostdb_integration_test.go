//go:build integration

package engine_test

import (
	"database/sql"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestOwnDatabaseByHost: an object that reads its own database by the address of the
// server is the same object in every database of the schema, though the server shows
// another name in each: schema refresh proves it, the lock it writes matches an installed
// database, two installed databases do not differ, and refresh again keeps the files.
// The port has the variable a dump gives it, a name of several tokens without quotes. A
// name that is another database stays a difference.
func TestOwnDatabaseByHost(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	dict := func(source string) string {
		return "CREATE DICTIONARY IF NOT EXISTS z@on (id UInt64)\nPRIMARY KEY id\nSOURCE(CLICKHOUSE(HOST '127.0.0.1' " +
			"PORT ${m.z.source.port} USER 'default' PASSWORD '${CH_PASSWORD}' " + source + "))\nLIFETIME(0) LAYOUT(FLAT())"
	}
	for name, object := range map[string]string{
		"table": dict("DB '${CH_DB}' TABLE 't'"),
		"query": dict("QUERY 'SELECT id FROM ${CH_DB}.t WHERE \\'${CH_DB}\\' != \\'\\''"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fsys := fstest.MapFS{
				"m/schema/t.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64) " +
					"ENGINE = @replicated(t) ORDER BY id")),
				"m/schema/z.sql":                       file(env.SQL(object)),
				"m/migrations/20260101000000_init.sql": file("SELECT 1"),
			}
			on := func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
				return testEngine(t, env, db, fsys, scratchDatabases(t, env),
					engine.WithVars(engine.Vars{"CH_DB": dbName(t, db), "CH_PASSWORD": "modhouse", "m.z.source.port": "9000"}),
					engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
			}
			//nolint:contextcheck // the database lives as long as the test
			refresh := func(fsys fstest.MapFS) *engine.Dump {
				t.Helper()
				d, err := one(on(chtest.Database(t, env), fsys).RefreshSchemas(ctx, engine.Modules("m")))
				if err != nil {
					t.Fatalf("refresh: %v", explain(err))
				}

				return d
			}
			d := refresh(fsys)
			locked := withDump(fsys, d)
			if got := string(refresh(locked).Lock.Marshal()); got != string(d.Lock.Marshal()) {
				t.Errorf("the lock refreshed again:\n%s\nwas\n%s", got, d.Lock.Marshal())
			}
			a, b := chtest.Database(t, env), chtest.Database(t, env)
			for _, db := range []*sql.DB{a, b} {
				eng := on(db, locked)
				if _, err := eng.Install(ctx); err != nil {
					t.Fatalf("install: %v", explain(err))
				}
				if err := eng.CheckSchemaLock(ctx); err != nil {
					t.Errorf("schema.lock: %v", explain(err))
				}
			}
			diffOK(t, a, b)

			// The dictionary of B reads A instead.
			execOK(t, b, env.SQL("DROP DICTIONARY z @on SYNC"))
			execOK(t, b, env.SQL(strings.NewReplacer("${CH_DB}", dbName(t, a), "${CH_PASSWORD}", "modhouse",
				"${m.z.source.port}", "9000").Replace(object)))
			if err := on(b, locked).CheckSchemaLock(ctx); err == nil {
				t.Error("a dictionary of another database matches the lock")
			}
		})
	}
}
