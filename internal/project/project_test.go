package project

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/kind"
)

func TestEffectOf(t *testing.T) {
	m := &Module{Objects: []ObjectEntry{
		{Pattern: "rmv_local_*", Replicas: ReplicasOnePerShard},
		{Pattern: "fct_*", Allow: map[string]string{"single_writer": "a union", "naming": "legacy"}},
		{Pattern: "fct_orders", Allow: map[string]string{"layer_order": "reads ahead"}},
		{Pattern: "dict_dynamic", Opaque: true},
	}}
	all := ReplicasAll
	for _, tc := range []struct {
		name, kind, engine, rel string
		replicated              bool
		want                    Effect
	}{
		{"rmv_a", kind.RMV, "MaterializedView", "rmv_a.sql", false, Effect{Replicas: ReplicasOne, Allow: []string{"on_cluster"}}},
		{"rmv_a", kind.RMV, "MaterializedView", "rmv_a.sql", true, Effect{Replicas: all}},
		{"rmv_local_a", kind.RMV, "MaterializedView", "", false, Effect{Replicas: ReplicasOnePerShard, Allow: []string{"on_cluster"}}},
		{"rmv_local_a", kind.RMV, "MaterializedView", "", true, Effect{Replicas: all}},
		{"mv_a", kind.MV, "MaterializedView", "mv_a.sql", false, Effect{Replicas: all}},
		{"kafka_q", kind.Table, "Kafka", "kafka/eu/kafka_q.sql", false, Effect{Replicas: all, Tags: []string{"external", "kafka", "eu"}}},
		{"fct_orders", kind.Table, "MergeTree", "core/fct_orders.sql", false, Effect{
			Replicas: all, Allow: []string{"naming", "single_writer", "layer_order"}, Tags: []string{"core"},
		}},
		{"dict_dynamic", kind.Dict, "", "dict_dynamic.sql", false, Effect{Replicas: all}},
		{"t", kind.Other, "", "", false, Effect{Replicas: all}},
	} {
		if got := EffectOf(m, tc.name, tc.kind, tc.engine, tc.rel, tc.replicated); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s (replicated %v): %+v, want %+v", tc.name, tc.replicated, got, tc.want)
		}
	}
	if got := EffectOf(nil, "fct_orders", kind.Table, "NATS", "x.sql", false); !reflect.DeepEqual(got,
		Effect{Replicas: all, Tags: []string{"external"}}) {
		t.Errorf("without a module: %+v", got)
	}
	// Opaque objects are looked up in every module, also without a schema file.
	p := &Project{Modules: []*Module{{Name: "a"}, m}}
	got := p.OpaqueOf(slices.Values([]string{"dict_dynamic", "fct_orders", "v_new"}))
	if !reflect.DeepEqual(got, map[string]bool{"dict_dynamic": true}) {
		t.Errorf("opaque: %v", got)
	}
}

func TestLockRoundTrip(t *testing.T) {
	l := &Lock{Version: LockVersion, ServerVersion: "25.3.1.1", Migration: 20260101000000, Objects: map[string]LockObject{
		"b_table": {
			Kind: "table", File: "tables/b_table.sql", Class: "passive", After: map[string]string{"x.y": "dict", "a-view.x": "ref", "c": "engine"},
			Unconfirmed: []string{"x.y"}, TableFunctions: []string{"numbers", "s3"}, Aggregates: true,
			PicksRows: true,
			DDL:       "CREATE TABLE b_table\n(\n    `id` UInt64\n)\nENGINE = Log",
		},
		"a-view.x": {Kind: "view", File: "a-view.x.sql", DDL: "CREATE VIEW `a-view.x` AS SELECT ' x '"},
		"odd":      {Kind: "table", DDL: "CREATE TABLE odd (s String DEFAULT 'a\x01') ENGINE = Log "},
	}}
	data := l.Marshal()
	want := "version: 6\nserver_version: \"25.3.1.1\"\nmigration: 20260101000000\nobjects:\n" +
		"  \"a-view.x\":\n    kind: view\n    file: a-view.x.sql\n    ddl: |-\n      CREATE VIEW `a-view.x` AS SELECT ' x '\n" +
		"  b_table:\n    kind: table\n    file: tables/b_table.sql\n    class: passive\n    after: {\"a-view.x\": ref, c: engine, \"x.y\": dict}\n" +
		"    unconfirmed: [\"x.y\"]\n    table_functions: [numbers, s3]\n    aggregates: true\n    picks_rows: true\n    ddl: |-\n      CREATE TABLE b_table\n      (\n          `id` UInt64\n      )\n" +
		"      ENGINE = Log\n" +
		"  odd:\n    kind: table\n    ddl: \"CREATE TABLE odd (s String DEFAULT 'a\\x01') ENGINE = Log \"\n"
	if string(data) != want {
		t.Fatalf("got\n%s", data)
	}
	back, err := ParseLock(data)
	if err != nil || back.ServerVersion != "25.3.1.1" || back.Migration != 20260101000000 || len(back.Objects) != 3 {
		t.Fatalf("%+v, %v", back, err)
	}
	for n, o := range l.Objects {
		if !reflect.DeepEqual(back.Objects[n], o) {
			t.Errorf("%s: got %q", n, back.Objects[n].DDL)
		}
	}
	if _, err := ParseLock([]byte("version: 7\n")); err == nil {
		t.Fatal("unsupported version accepted")
	}
	for _, v := range []string{"1", "5"} {
		if _, err := ParseLock([]byte("version: " + v + "\n")); err == nil || !strings.Contains(err.Error(), "schema refresh") {
			t.Fatalf("version %s: %v", v, err)
		}
	}
	if string((&Lock{}).Marshal()) != "version: 6\nobjects: {}\n" {
		t.Fatal("empty lock")
	}
}
