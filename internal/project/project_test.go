package project

import (
	"reflect"
	"strings"
	"testing"
)

func TestDefaultPhases(t *testing.T) {
	ph := DefaultPhases()
	if len(ph) != 9 || !ph[4].Exempts("on_cluster") || ph[4].Replicas != ReplicasOne || !ph[5].HasTag("external") {
		t.Fatalf("%+v", ph)
	}
}

func TestLockRoundTrip(t *testing.T) {
	l := &Lock{Version: LockVersion, ServerVersion: "25.3.1.1", Objects: map[string]LockObject{
		"b_table": {
			Kind: "table", Class: "passive", After: map[string]string{"x.y": "dict", "a-view.x": "ref", "c": "engine"},
			DDL: "CREATE TABLE b_table\n(\n    `id` UInt64\n)\nENGINE = Log",
		},
		"a-view.x": {Kind: "view", DDL: "CREATE VIEW `a-view.x` AS SELECT ' x '"},
		"odd":      {Kind: "table", DDL: "CREATE TABLE odd (s String DEFAULT 'a\x01') ENGINE = Log "},
	}}
	data := l.Marshal()
	want := "version: 3\nserver_version: \"25.3.1.1\"\nobjects:\n" +
		"  \"a-view.x\":\n    kind: view\n    ddl: |-\n      CREATE VIEW `a-view.x` AS SELECT ' x '\n" +
		"  b_table:\n    kind: table\n    class: passive\n    after: {\"a-view.x\": ref, c: engine, \"x.y\": dict}\n    ddl: |-\n      CREATE TABLE b_table\n      (\n          `id` UInt64\n      )\n" +
		"      ENGINE = Log\n" +
		"  odd:\n    kind: table\n    ddl: \"CREATE TABLE odd (s String DEFAULT 'a\\x01') ENGINE = Log \"\n"
	if string(data) != want {
		t.Fatalf("got\n%s", data)
	}
	back, err := ParseLock(data)
	if err != nil || back.ServerVersion != "25.3.1.1" || len(back.Objects) != 3 {
		t.Fatalf("%+v, %v", back, err)
	}
	for n, o := range l.Objects {
		if !reflect.DeepEqual(back.Objects[n], o) {
			t.Errorf("%s: got %q", n, back.Objects[n].DDL)
		}
	}
	if _, err := ParseLock([]byte("version: 4\n")); err == nil {
		t.Fatal("unsupported version accepted")
	}
	if _, err := ParseLock([]byte("version: 1\n")); err == nil || !strings.Contains(err.Error(), "schema refresh") {
		t.Fatalf("version 1: %v", err)
	}
	if _, err := ParseLock([]byte("version: 2\n")); err != nil {
		t.Fatalf("version 2: %v", err)
	}
	if string((&Lock{}).Marshal()) != "version: 3\nobjects: {}\n" {
		t.Fatal("empty lock")
	}
}
