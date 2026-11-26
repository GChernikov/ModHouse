package project

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/kind"
)

func TestPolicies(t *testing.T) {
	ps := append(DefaultPolicies(),
		Policy{Match: Selector{Engine: []string{"*MergeTree"}}, Tags: []string{"storage"}},
		Policy{Match: Selector{Kind: []string{kind.RMV}, Engine: []string{"MaterializedView"}}, Replicas: ReplicasAll})
	for _, tc := range []struct {
		kind, engine string
		want         Effect
	}{
		{kind.RMV, "MaterializedView", Effect{Replicas: ReplicasAll, Allow: []string{"on_cluster"}}},
		{kind.MV, "MaterializedView", Effect{Replicas: ReplicasAll}},
		{kind.Table, "Kafka", Effect{Replicas: ReplicasAll, Tags: []string{"external"}}},
		{kind.Table, "ReplicatedMergeTree", Effect{Replicas: ReplicasAll, Tags: []string{"storage"}}},
		{kind.Other, "", Effect{Replicas: ReplicasAll}},
	} {
		if got := Apply(ps, tc.kind, tc.engine, ""); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s %s: %+v, want %+v", tc.kind, tc.engine, got, tc.want)
		}
	}
	if e := Apply(DefaultPolicies(), kind.RMV, "MaterializedView", ""); e.Replicas != ReplicasOne || !e.Allows("on_cluster") {
		t.Errorf("default rmv policy: %+v", e)
	}
	// A folder of schema/, its subfolders included; with another condition, both hold.
	folders := []Policy{
		{Match: Selector{Folder: []string{"kafka"}}, Tags: []string{"external"}},
		{Match: Selector{Folder: []string{"/a/b/"}}, Tags: []string{"x"}},
		{Match: Selector{Folder: []string{"a"}, Kind: []string{kind.View}}, Allow: []string{"naming"}},
	}
	for rel, want := range map[string][]string{
		"kafka/q.sql": {"external"}, "kafka/sub/q.sql": {"external"}, "kafkaesque/q.sql": nil, "a/b/c.sql": {"x"},
		"a/q.sql": nil, "q.sql": nil, "": nil,
	} {
		if got := Apply(folders, kind.Table, "Memory", rel).Tags; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", rel, got, want)
		}
	}
	if !Apply(folders, kind.View, "View", "a/v.sql").Allows("naming") || Apply(folders, kind.Table, "Memory",
		"a/t.sql").Allows("naming") {
		t.Error("folder and kind together")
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
