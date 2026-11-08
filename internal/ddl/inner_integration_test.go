//go:build integration

package ddl_test

import (
	"context"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// The kept guess K1 (docs/research/GUESSES.md): the inner table of a materialized view
// without TO is named with a leading "." (.inner. / .inner_id.) on every version of the
// matrix, and Tables skips it.
func TestInnerTableSkipped(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := context.Background()
	db := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE t (k UInt64) ENGINE = MergeTree ORDER BY k",
		"CREATE MATERIALIZED VIEW mv ENGINE = MergeTree ORDER BY k AS SELECT k FROM t",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var inner string
	if err := db.QueryRowContext(ctx, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
		"AND name NOT IN ('t', 'mv')").Scan(&inner); err != nil {
		t.Fatalf("the inner table: %v", err)
	}
	if len(inner) < len(".inner") || inner[:len(".inner")] != ".inner" {
		t.Fatalf("inner table named %q, want .inner…", inner)
	}
	tables, err := ddl.Tables(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 2 || tables[0].Name != "mv" || tables[1].Name != "t" {
		t.Fatalf("Tables: %+v", tables)
	}
}
