//go:build integration

package modhouse_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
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
			"ENGINE = ReplacingMergeTree(v) ORDER BY id COMMENT '${PREFIX}orders'"),
	}
	f.engine(t, modhouse.WithVars(modhouse.Vars{"PREFIX": "dev_"})) // schema refresh writes the lock
	lock := f.fs["m/schema.lock"]
	if text := string(lock.Data); !strings.Contains(text, "COMMENT '${PREFIX}orders'") ||
		strings.Contains(text, "dev_") || !strings.Contains(text, "server_version") {
		t.Fatalf("schema.lock:\n%s", text)
	}

	other := func(t *testing.T, comment string, v string) error {
		t.Helper()
		g := newFixture(t)
		g.exec(t, strings.Replace(string(g.sql("CREATE TABLE t%s (id UInt64, v UInt32) "+
			"ENGINE = ReplacingMergeTree(v) ORDER BY id COMMENT 'X'").Data), "'X'", "'"+comment+"'", 1))
		g.fs = fstest.MapFS{"m/schema/01_table/t.sql": f.fs["m/schema/01_table/t.sql"], "m/schema.lock": lock}
		g.locked = true

		return g.engine(t, modhouse.WithVars(modhouse.Vars{"PREFIX": v})).CheckSchemaLock(context.Background())
	}
	t.Run("empty prefix", func(t *testing.T) {
		t.Parallel()
		if err := other(t, "orders", ""); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("placeholders are not ignored", func(t *testing.T) {
		t.Parallel()
		var lockErr *modhouse.SchemaLockError
		err := other(t, "orders", "prod_")
		if !errors.As(err, &lockErr) || len(lockErr.Diffs) != 1 ||
			!strings.Contains(lockErr.Diffs[0].Diff, "- COMMENT 'prod_orders'") ||
			!strings.Contains(lockErr.Diffs[0].Diff, "+ COMMENT 'orders'") {
			t.Fatalf("want a diff of the comment, got %v", err)
		}
	})
}
