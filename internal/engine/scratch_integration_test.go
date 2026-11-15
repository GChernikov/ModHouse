//go:build integration

package engine_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestScratchBaseIgnoresNaming: the scratch install of check consistency installs the
// base without rule naming, which was turned on after the base named its objects (the
// view orders_view, renamed v_orders by a migration since); the head is checked by it.
func TestScratchBaseIgnoresNaming(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	view := func(name string) *fstest.MapFile {
		return file(env.SQL("CREATE VIEW IF NOT EXISTS " + name + "@on AS SELECT 1 AS x"))
	}
	base := fstest.MapFS{
		"m/schema/orders_view.sql":             view("orders_view"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	head := fstest.MapFS{
		"m/schema/v_orders.sql":                  view("v_orders"),
		"m/migrations/20260101000000_init.sql":   file("SELECT 1"),
		"m/migrations/20260102000000_rename.sql": file(env.SQL("RENAME TABLE orders_view TO v_orders@on")),
	}
	install := func(fsys fstest.MapFS) error {
		opts := []engine.Option{
			engine.WithAppliedBy("test"),
			engine.WithNaming(engine.Naming{Kinds: map[string]string{"view": "v_*"}}),
		}
		if env.IsCluster() {
			opts = append(opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
		}
		eng, err := engine.New(chtest.Database(t, env), fsys, opts...) //nolint:contextcheck // lives as long as the test
		if err != nil {
			t.Fatal(err)
		}

		return eng.InstallScratch(ctx, engine.BaseFS(base))
	}
	if err := install(head); err != nil {
		t.Fatalf("a base named before naming: %v", err)
	}
	bad := fstest.MapFS{
		"m/schema/orders_view.sql":             view("orders_view"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	if err := install(bad); err == nil || !strings.Contains(err.Error(), "install HEAD") {
		t.Fatalf("a head against naming: %v", err)
	}
}
