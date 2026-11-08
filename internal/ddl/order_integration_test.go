//go:build integration

package ddl_test

import (
	"errors"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// The server refuses to drop an object a view, a materialized view or a dictionary
// depends on (check_referential_table_dependencies): dropped in the reverse of an order
// of creation, the objects prove it; an order without an edge is refused.
func TestDropInOrder(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("the check does not depend on the topology (single topology)")
	}
	for name, tc := range map[string]struct {
		create  []string
		order   []ddl.Dropped
		refused string
	}{
		"view": {
			[]string{"CREATE TABLE t (a UInt8) ENGINE = Memory", "CREATE VIEW v AS SELECT a FROM t"},
			[]ddl.Dropped{{Name: "t", Kind: "table"}, {Name: "v", Kind: "view"}},
			"t",
		},
		"materialized view": {
			[]string{
				"CREATE TABLE s (a UInt8) ENGINE = Memory", "CREATE TABLE d (a UInt8) ENGINE = Memory",
				"CREATE MATERIALIZED VIEW mv TO d AS SELECT a FROM s",
			},
			[]ddl.Dropped{{Name: "d", Kind: "table"}, {Name: "mv", Kind: "mv"}, {Name: "s", Kind: "table"}},
			"d",
		},
		"dictionary": {
			[]string{
				"CREATE TABLE src (k UInt64, v String) ENGINE = Memory",
				"CREATE DICTIONARY dict (k UInt64, v String) PRIMARY KEY k SOURCE(CLICKHOUSE(TABLE 'src' USER 'default' " +
					"PASSWORD 'modhouse')) LIFETIME(0) LAYOUT(HASHED())",
			},
			[]ddl.Dropped{{Name: "src", Kind: "table"}, {Name: "dict", Kind: "dict"}},
			"src",
		},
		"reverse order": {
			[]string{"CREATE TABLE t (a UInt8) ENGINE = Memory", "CREATE VIEW v AS SELECT a FROM t"},
			[]ddl.Dropped{{Name: "v", Kind: "view"}, {Name: "t", Kind: "table"}},
			"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			for _, q := range tc.create {
				if _, err := db.ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			err := ddl.DropInOrder(t.Context(), db, tc.order, "", nil)
			var unproved *ddl.UnprovedOrderError
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("drop: %v", err)
			case tc.refused != "" && (!errors.As(err, &unproved) || unproved.Object != tc.refused):
				t.Fatalf("want %s refused, got %v", tc.refused, err)
			}
		})
	}
}
