//go:build integration

package engine_test

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestCanonicalDatabaseNamedLikeColumn: two databases with the same schema, one named
// like a Nested column of the schema, have equal canonical DDL: only qualifications of
// objects of the database are removed, `<db>.name` of the column stays.
func TestCanonicalDatabaseNamedLikeColumn(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	a, b := chtest.Database(t, env), chtest.Database(t, env)
	col := dbName(t, a)
	for _, db := range []string{col, dbName(t, b)} {
		conn := a
		if db != col {
			conn = b
		}
		for _, q := range []string{
			"CREATE TABLE " + db + ".t (id UInt64, " + col + " Nested(name String), " +
				"v UInt32) ENGINE = ReplacingMergeTree(v) ORDER BY id",
			"CREATE DICTIONARY " + db + ".d (id UInt64, name String) PRIMARY KEY id " +
				"SOURCE(CLICKHOUSE(QUERY 'SELECT id, " + col + ".name[1] AS name\n  FROM " + db + ".t' DB '" + db +
				"' PASSWORD 'modhouse')) LIFETIME(0) LAYOUT(FLAT())",
			"CREATE VIEW " + db + ".v AS SELECT id, " + col + ".name, dictGet('" + db + ".d', 'name', id) AS n " +
				"FROM " + db + ".t",
		} {
			if _, err := conn.ExecContext(t.Context(), q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	diffOK(t, a, b)
}

// TestSchemaLockEnvironment: schema.lock written by schema refresh holds canonical DDL
// with placeholders (sentinel values); another environment (an empty prefix) compares
// by expanding them with its values, and a real difference is reported as a diff.
func TestSchemaLockEnvironment(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs = fstest.MapFS{
		"m/schema/01_table/t.sql": f.sql("CREATE TABLE IF NOT EXISTS t%s (id UInt64, v UInt32) " +
			"ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:1', kafka_topic_list = '${PREFIX}orders', " +
			"kafka_group_name = 'g', kafka_format = 'JSONEachRow'"),
	}
	f.engine(t, engine.WithVars(engine.Vars{"PREFIX": "dev_"})) // schema refresh writes the lock
	lock := f.fs["m/schema.lock"]
	if text := string(lock.Data); !strings.Contains(text, "kafka_topic_list = '${PREFIX}orders'") ||
		strings.Contains(text, "dev_") || !strings.Contains(text, "server_version") {
		t.Fatalf("schema.lock:\n%s", text)
	}

	other := func(t *testing.T, topic string, v string) error {
		t.Helper()
		g := newFixture(t)
		g.exec(t, strings.Replace(string(g.sql("CREATE TABLE t%s (id UInt64, v UInt32) "+
			"ENGINE = Kafka SETTINGS kafka_broker_list = 'localhost:1', kafka_topic_list = 'X', "+
			"kafka_group_name = 'g', kafka_format = 'JSONEachRow'").Data), "'X'", "'"+topic+"'", 1))
		g.fs = fstest.MapFS{"m/schema/01_table/t.sql": f.fs["m/schema/01_table/t.sql"], "m/schema.lock": lock}
		g.lockWritten = true

		return g.engine(t, engine.WithVars(engine.Vars{"PREFIX": v})).CheckSchemaLock(t.Context())
	}
	t.Run("empty prefix", func(t *testing.T) {
		t.Parallel()
		if err := other(t, "orders", ""); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("placeholders are not ignored", func(t *testing.T) {
		t.Parallel()
		var lockErr *engine.SchemaLockError
		err := other(t, "orders", "prod_")
		if !errors.As(err, &lockErr) || len(lockErr.Diffs) != 1 ||
			!strings.Contains(lockErr.Diffs[0].Diff, "'prod_orders'") ||
			!strings.Contains(lockErr.Diffs[0].Diff, "'orders'") {
			t.Fatalf("want a diff of the topic, got %v", err)
		}
	})
}
