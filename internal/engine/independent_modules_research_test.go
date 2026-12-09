//go:build integration && corpus && research

package engine_test

import (
	"database/sql"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestResearchIndependentModules explores the current dump/restore primitives
// for an external schema with multiple modules and a shared database.
// All temporary candidates are staged in memory; only the combined proof is
// meaningful. This fixture does not implement a production scope API.
func TestResearchIndependentModules(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	execOK(t, a, "CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id")
	execOK(t, a, "CREATE VIEW events_report AS SELECT id FROM events")
	execOK(t, a, "CREATE TABLE external_migration_journal (version UInt64) ENGINE = MergeTree ORDER BY version")
	const kafka = " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'events', kafka_group_name = 'g', kafka_format = 'JSONEachRow'"
	execOK(t, a, "CREATE TABLE queue_a"+kafka)
	execOK(t, a, "CREATE TABLE `queue-a`"+kafka)
	fsys := fstest.MapFS{
		"core/module.yaml": file(""),
		"reports/module.yaml": file("depends_on: [core]"),
	}
	vars := engine.Vars{"CH_DB": dbName(t, a)}
	newEngine := func(conn *sql.DB, project fstest.MapFS, values engine.Vars) *engine.Engine {
		return testEngine(t, env, conn, project, engine.WithVars(values), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	src := newEngine(a, fsys, vars)
	// With no previous declarations or prefix and no owner map, each module
	// sees all objects. The database catalog alone cannot assign modules.
	for _, name := range []string{"core", "reports"} {
		d, err := src.Dump(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Files) != 5 {
			t.Fatalf("expected unowned objects in both independent dumps, %s: %d", name, len(d.Files))
		}
	}
	owners := map[string]string{"events": "core", "queue_a": "core", "events_report": "reports", "queue-a": "reports"}
	patterns := []string{"events", "queue_a", "events_report", "queue-a"}
	raw := make(map[string]*engine.Dump)
	portable := make(map[string]*engine.Dump)
	for _, name := range []string{"core", "reports"} {
		opts := []engine.RunOption{engine.Owners(owners), engine.Objects(patterns...)}
		d, err := src.Dump(ctx, name, opts...)
		if err != nil {
			t.Fatal(err)
		}
		p, err := src.Dump(ctx, name, append(opts, engine.Portable())...)
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Files) != 2 || len(p.Portable.Variables) != 1 {
			t.Fatalf("unexpected module scope or variables for %s", name)
		}
		for _, f := range d.Files {
			if owners[f.Object] != name {
				t.Fatalf("incorrect ownership for %s", f.Object)
			}
		}
		raw[name], portable[name] = d, p
	}
	// Each per-module portable allocator is independent, so colliding
	// normalized names can accidentally imply one shared variable.
	if portable["core"].Portable.Variables[0].Name != portable["reports"].Portable.Variables[0].Name {
		t.Fatal("expected a cross-module collision in the current allocator")
	}
	// Stage both modules using one shared reservation/values map. This callback
	// deliberately defers source validation to the combined project below;
	// no staged result is published or returned to an external caller.
	module := fsys
	candidates := make(map[string]*engine.Dump)
	for _, name := range []string{"core", "reports"} {
		d, next, err := researchReconcile(ctx, nil, raw[name], portable[name], "CH_DB", vars,
			func(*engine.Dump, engine.Vars) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		vars = next
		candidates[name] = d
		module = withDump(module, d)
	}
	if vars["QUEUE_A_KAFKA_BROKER_LIST"] != "kafka:9092" || vars["QUEUE_A_KAFKA_BROKER_LIST_2"] != "kafka:9092" {
		t.Fatal("expected distinct global names for independent module bindings")
	}
	if err := newEngine(a, module, vars).CheckSchemaLock(ctx); err != nil {
		t.Fatalf("combined source lock: %v", err)
	}
	b := chtest.Database(t, env)
	targetVars := maps.Clone(vars)
	targetVars["CH_DB"] = dbName(t, b)
	target := newEngine(b, module, targetVars)
	if _, err := target.Install(ctx); err != nil {
		t.Fatalf("combined module restore: %v", err)
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	// Compare the whole database, tolerating ONLY the explicitly excluded
	// migration journal. A missing managed dependency or unexpected object
	// cannot be silently treated as an exclusion.
	prove := func() bool {
		t.Helper()
		rep, err := engine.Diff(ctx, a, b)
		if err != nil {
			t.Fatal(err)
		}
		return rep.Matching == 4 && strings.Join(rep.OnlySource, ",") == "external_migration_journal" &&
			len(rep.OnlyTarget)+len(rep.Different)+len(rep.Fires) == 0
	}
	if !prove() {
		t.Fatal("combined scoped proof failed")
	}
	// The view must actually read the core table after ordered installation.
	execOK(t, b, "INSERT INTO events VALUES (1)")
	if got := chtest.Strings(t, b, "SELECT toString(id) FROM events_report"); len(got) != 1 || got[0] != "1" {
		t.Fatal("cross-module dependency did not work")
	}
	// Reject a silent scope omission. The same proof should now fail even
	// though the explicit exclusion of the journal has not changed.
	execOK(t, a, "CREATE TABLE unexpected_table (id UInt64) ENGINE = MergeTree ORDER BY id")
	if prove() {
		t.Fatal("scope proof silently ignored an unexpected source object")
	}
	t.Log("explicit owners and shared parameter reservation produced two modules with a working cross-module view; unexpected source object rejected")
}
