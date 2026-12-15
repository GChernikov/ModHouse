//go:build integration

package ddl_test

import (
	"database/sql"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// TestReplicaDDL: a table of one definition gives one text even when its UUID is another on
// each replica; a column more on one of them gives two.
func TestReplicaDDL(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("needs two replicas")
	}
	db := chtest.Database(t, env)
	name := chtest.Scalar[string](t, db, "SELECT currentDatabase()")
	other, err := sql.Open("clickhouse", env.ReplicaDSN(t, 1, name))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, c := range []*sql.DB{db, other} {
		for _, table := range []string{"same", "differs"} {
			if _, err := c.ExecContext(t.Context(), "CREATE TABLE "+table+" (id UInt64) ENGINE = MergeTree ORDER BY id"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := other.ExecContext(t.Context(), "ALTER TABLE differs ADD COLUMN n UInt8"); err != nil {
		t.Fatal(err)
	}
	texts, err := ddl.ReplicaDDL(t.Context(), db, env.Cluster, name)
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 2 || len(texts["same"]) != 1 || len(texts["differs"]) != 2 {
		t.Errorf("got %q", texts)
	}
}
