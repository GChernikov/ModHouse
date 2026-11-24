//go:build integration

package engine_test

import (
	"slices"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestInstallRunsNoRules: rules never stop an install, a scratch one included: the base
// named its view before rule naming was turned on (orders_view, renamed v_orders by a
// migration since), and a head against naming installs too; lint reports it.
func TestInstallRunsNoRules(t *testing.T) {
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
	newEngine := func(fsys fstest.MapFS) *engine.Engine {
		opts := []engine.Option{
			engine.WithAppliedBy("test"),
			engine.WithNaming(engine.Naming{Kinds: map[string]string{"view": "v_*"}}),
			engine.WithRuleLevel("naming", engine.LevelError),
		}
		if env.IsCluster() {
			opts = append(opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
		}
		eng, err := engine.New(chtest.Database(t, env), fsys, opts...)
		if err != nil {
			t.Fatal(err)
		}

		return eng
	}
	if err := newEngine(head).InstallScratch(ctx, engine.BaseFS(base)); err != nil {
		t.Fatalf("a base named before naming: %v", err)
	}
	bad := newEngine(base)
	if err := bad.InstallScratch(ctx); err != nil {
		t.Fatalf("a head against naming: %v", err)
	}
	rep, err := bad.Validate(ctx)
	if err != nil || !slices.ContainsFunc(rep.Violations, func(v engine.Violation) bool { return v.Rule == "naming" }) {
		t.Fatalf("lint of a head against naming: %+v %v", rep, err)
	}
}
