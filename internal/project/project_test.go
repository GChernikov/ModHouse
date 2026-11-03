package project

import "testing"

func TestDefaultPhases(t *testing.T) {
	ph := DefaultPhases()
	if len(ph) != 9 || !ph[4].Exempts("on_cluster") || ph[4].Replicas != ReplicasOne || !ph[5].HasTag("external") {
		t.Fatalf("%+v", ph)
	}
}

func TestLockRoundTrip(t *testing.T) {
	l := &Lock{Version: LockVersion, Objects: map[string]LockObject{
		"b_table":  {Kind: "table", DDLSHA256: "bb"},
		"a-view.x": {Kind: "view", DDLSHA256: "aa"},
	}}
	data := l.Marshal()
	want := "version: 1\nobjects:\n  \"a-view.x\": {kind: view, ddl_sha256: \"aa\"}\n" +
		"  b_table: {kind: table, ddl_sha256: \"bb\"}\n"
	if string(data) != want {
		t.Fatalf("got\n%s", data)
	}
	back, err := ParseLock(data)
	if err != nil || len(back.Objects) != 2 || back.Objects["a-view.x"].DDLSHA256 != "aa" {
		t.Fatalf("%+v, %v", back, err)
	}
	if _, err := ParseLock([]byte("version: 2\n")); err == nil {
		t.Fatal("unsupported version accepted")
	}
	if string((&Lock{}).Marshal()) != "version: 1\nobjects: {}\n" {
		t.Fatal("empty lock")
	}
}
