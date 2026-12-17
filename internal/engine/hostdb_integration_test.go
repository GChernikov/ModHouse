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
// database, and refresh again keeps the files. diff of two installed databases matches
// them as unverified; a value of the query that is the name of the database, which refresh
// knows from the variable, is data for diff.
// The port has the variable a dump gives it, a name of several tokens without quotes. A
// name that is another database stays a difference.
func TestOwnDatabaseByHost(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	dict := func(source string) string {
		return "CREATE DICTIONARY IF NOT EXISTS z@on (id UInt64)\nPRIMARY KEY id\nSOURCE(CLICKHOUSE(HOST '127.0.0.1' " +
			"PORT ${m.z.source.port} USER 'default' PASSWORD '${CH_PASSWORD}' " + source + "))\nLIFETIME(0) LAYOUT(FLAT())"
	}
	for name, c := range map[string]struct {
		object  string
		differs bool
	}{
		"table": {dict("DB '${CH_DB}' TABLE 't'"), false},
		"query": {dict("QUERY 'SELECT id FROM ${CH_DB}.t WHERE id > 0'"), false},
		"value": {dict("QUERY 'SELECT id FROM ${CH_DB}.t WHERE \\'${CH_DB}\\' != \\'\\''"), true},
	} {
		object := c.object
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
			rep, err := engine.Diff(ctx, a, b)
			if err != nil {
				t.Fatal(err)
			}
			if c.differs {
				want(t, "different", len(rep.Different), 1)
				want(t, "unverified", rep.UnverifiedDatabases, []string{})
			} else {
				want(t, "ok", rep.OK(), true)
				want(t, "unverified", rep.UnverifiedDatabases, []string{"z"})
			}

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

// TestDiffKeepsValues (docs/spec/TESTS_FORMAT.md, "Canonical DDL"): of two live databases a
// value of a query is data, also the name of the database or of an object in it; what
// names the database by its place is the database, as unverified where it may be that of
// another server.
func TestDiffKeepsValues(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	dict := func(source string) string {
		return "CREATE DICTIONARY o @on (id UInt64, label String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' " + source + ")) LIFETIME(0) LAYOUT(FLAT())"
	}
	const (
		same = iota
		unverified
		differs
	)
	cases := map[string]struct {
		object string
		want   int
	}{
		"a value":           {dict("QUERY $q$SELECT toUInt64(1) AS id, '${DB}' AS label$q$"), differs},
		"a value of both":   {dict("QUERY $q$SELECT toUInt64(1) AS id, 'prod' AS label$q$"), same},
		"a value db.object": {dict("QUERY $q$SELECT id, '${DB}.events' AS label FROM ${DB}.events$q$"), differs},
		"a predicate":       {dict("QUERY $q$SELECT id, tenant AS label FROM ${DB}.events WHERE tenant = '${DB}'$q$"), differs},
		"an invalidation by data": {
			dict("TABLE 'events' INVALIDATE_QUERY $q$SELECT max(id) FROM ${DB}.events WHERE tenant = '${DB}'$q$"), differs,
		},
		"an invalidation by parts": {
			dict("TABLE 'events' INVALIDATE_QUERY $q$SELECT max(modification_time) FROM system.parts " +
				"WHERE database = '${DB}'$q$"), same,
		},
		"a qualifier": {dict("QUERY $q$SELECT id, tenant AS label FROM ${DB}.events$q$"), same},
		"a database":  {dict("DB '${DB}' TABLE 'events'"), same},
		"a host":      {dict("HOST '127.0.0.1' DB '${DB}' TABLE 'events'"), unverified},
		"a host and a query": {
			dict("HOST '127.0.0.1' QUERY $q$SELECT id, tenant AS label FROM ${DB}.events$q$"), unverified,
		},
		"a host and a value": {
			dict("HOST '127.0.0.1' QUERY $q$SELECT id, '${DB}' AS label FROM ${DB}.events$q$"), differs,
		},
		"a host and one database of both": {dict("HOST '127.0.0.1' DB 'system' QUERY 'SELECT toUInt64(1) AS id, name AS label FROM system.one, " +
			"system.databases LIMIT 1'"), same},
		"remote": {
			"CREATE VIEW o @on AS SELECT id FROM remote('127.0.0.1:9000', '${DB}', 'events', 'default', 'modhouse')", unverified,
		},
		"remote and a value": {
			"CREATE VIEW o @on AS SELECT id, '${DB}' AS label FROM remote('127.0.0.1:9000', '${DB}', 'events', 'default', " +
				"'modhouse')", differs,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			//nolint:contextcheck // the databases live as long as the test
			a, b := chtest.Database(t, env), chtest.Database(t, env)
			for _, db := range []*sql.DB{a, b} {
				object := strings.ReplaceAll(c.object, "${DB}", dbName(t, db)) //nolint:contextcheck // a test helper
				for _, q := range []string{
					"CREATE TABLE events @on (id UInt64, tenant String, label String) ENGINE = @replicated(events) ORDER BY id", object,
				} {
					if _, err := db.ExecContext(ctx, env.SQL(q)); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, dbs := range [][2]*sql.DB{{a, b}, {b, a}} {
				rep, err := engine.Diff(ctx, dbs[0], dbs[1])
				if err != nil {
					t.Fatal(err)
				}
				got := same
				switch {
				case len(rep.Different) == 1 && rep.Different[0].Object == "o" && rep.Matching == 1:
					got = differs
				case !rep.OK() || len(rep.Unverified) != 0:
					t.Fatalf("%+v", rep)
				case len(rep.UnverifiedDatabases) == 1:
					got = unverified
				}
				if got != c.want {
					t.Errorf("got %d, want %d: %+v", got, c.want, rep)
				}
			}
		})
	}
}
