//go:build integration && corpus && research

package engine_test

import (
	"cmp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/server"
)

// TestResearchIndependentCorpus establishes a baseline without giving the dump
// or restore engine access to migration files, existing schema files or a
// migration lock. The corpus runner alone knows the external migration format.
// Known fixture passwords are supplied explicitly; this is not recovery of secrets.
func TestResearchIndependentCorpus(t *testing.T) {
	env := chtest.LoadEnv(t)
	for _, s := range corpus {
		t.Run(s.name, func(t *testing.T) {
			if want := cmp.Or(s.topology, "single"); want != env.Topology {
				t.Skipf("written for %s topology", want)
			}
			ctx := t.Context()
			a := chtest.Database(t, env)
			var version string
			if err := a.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
				t.Fatal(err)
			}
			if (s.since != "" && server.Older(version, s.since)) ||
				(s.refusedFrom != "" && !server.Older(version, s.refusedFrom)) {
				t.Skipf("unsupported source schema on %s", version)
			}
			execMigrations(t, a, s.migrations(t, corpusVars{db: dbName(t, a), password: "modhouse"}))
			// The empty module is a temporary adapter to the current project API.
			// Preserve corpus module configuration (topology/ownership), but no SQL.
			fsys := fstest.MapFS{"c/module.yaml": file(s.module)}
			opts := []engine.Option{engine.WithRuleLevel("idempotent_ddl", engine.LevelDisabled)}
			d, err := testEngine(t, env, a, fsys, opts...).Dump(ctx, "c")
			if err != nil {
				t.Fatalf("metadata dump: %v", err)
			}
			for _, f := range d.Files {
				if strings.Contains(string(f.Content), "[HIDDEN]") {
					t.Logf("metadata alone cannot recover a hidden value in %s", f.Object)
				}
			}
			restorePasswords(d)
			b := chtest.Database(t, env)
			restored := withDump(fsys, d)
			if _, err := testEngine(t, env, b, restored, opts...).Install(ctx); err != nil {
				t.Fatalf("restore without migration files: %v", err)
			}
			diffOK(t, a, b)
			t.Logf("metadata round trip: %d objects; fixture secrets supplied separately", len(d.Files))
		})
	}
}

// TestResearchIndependentParameters measures the current portable classifier,
// not a proposed policy. Equal broker values must not merge independent slots.
func TestResearchIndependentParameters(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	execOK(t, a, "CREATE TABLE bets_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.bets', kafka_group_name = 'bets', kafka_format = 'JSONEachRow', kafka_num_consumers = 1")
	execOK(t, a, "CREATE TABLE payments_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.payments', kafka_group_name = 'payments', kafka_format = 'JSONEachRow', kafka_num_consumers = 2")
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	eng := testEngine(t, env, a, fsys)
	first, err := eng.Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	var names = map[string]bool{}
	for _, v := range first.Portable.Variables {
		if names[v.Name] {
			t.Fatalf("duplicate parameter name %s", v.Name)
		}
		names[v.Name] = true
		t.Logf("classified: %s %s -> %s", v.Object, v.Place, v.Name)
	}
	if !names["BETS_QUEUE_KAFKA_BROKER_LIST"] || !names["PAYMENTS_QUEUE_KAFKA_BROKER_LIST"] {
		t.Fatal("equal broker values did not produce independent parameters")
	}
	for _, f := range first.Files {
		t.Logf("object %s: topic literal=%t", f.Object, strings.Contains(string(f.Content), "dev."))
	}
	second, err := eng.Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Lock.Marshal()) != string(second.Lock.Marshal()) {
		t.Error("unchanged source produced a different lock")
	}
	if len(first.Files) != len(second.Files) {
		t.Fatal("unchanged source produced different file counts")
	}
	for i, f := range first.Files {
		if f.Path != second.Files[i].Path || string(f.Content) != string(second.Files[i].Content) {
			t.Errorf("unchanged source produced a different file: %s", f.Path)
		}
	}
}
