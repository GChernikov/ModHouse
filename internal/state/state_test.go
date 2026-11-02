package state

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestModuleState(t *testing.T) {
	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	j := Journal{
		{Module: "a", Version: 0, Action: Bootstrap, EventAt: at(1)},
		{Module: "a", Version: 1, Action: Bootstrap, EventAt: at(1)},
		{Module: "a", Version: 2, Action: Executed, EventAt: at(2), Checksum: "old"},
		{Module: "a", Version: 2, Action: Rollback, EventAt: at(3)},
		{Module: "a", Version: 2, Action: Reapply, EventAt: at(4), Checksum: "new"},
		{Module: "a", Version: 3, Action: Failed, EventAt: at(5)},
		{Module: "a", Version: 4, Action: Executed, EventAt: at(6)},
		{Module: "a", Version: 4, Action: Rollback, EventAt: at(7)},
		{Module: "b", Version: 5, Action: Executed, EventAt: at(8)},
	}
	a := j.Module("a")
	if !a.Installed() {
		t.Fatal("a not installed")
	}
	if got := a.AppliedVersions(); !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("applied %v", got)
	}
	if e, ok := a.Applied(2); !ok || e.Checksum != "new" {
		t.Fatalf("version 2: %+v %v", e, ok)
	}
	if a.MaxApplied() != 2 {
		t.Fatalf("max applied %d", a.MaxApplied())
	}
	if b := j.Module("b"); b.Installed() || b.MaxApplied() != 5 {
		t.Fatalf("b: installed=%v max=%d", b.Installed(), b.MaxApplied())
	}
	if got := j.Modules(); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("modules %v", got)
	}
}

func TestDDLSettings(t *testing.T) {
	s, err := DDLSettings(true, map[string]string{"distributed_ddl_task_timeout": "300"})
	if err != nil || s[OutputModeSetting] != "throw" || s["distributed_ddl_task_timeout"] != "300" {
		t.Fatalf("cluster: %v %v", s, err)
	}
	if s, _ := DDLSettings(false, nil); len(s) != 0 {
		t.Fatalf("single: %v", s)
	}
	if _, err := DDLSettings(true, map[string]string{OutputModeSetting: "none"}); !errors.Is(err, ErrOutputModeOverride) {
		t.Fatalf("override: %v", err)
	}
	if _, err := DDLSettings(true, map[string]string{OutputModeSetting: "throw"}); err != nil {
		t.Fatalf("explicit throw: %v", err)
	}
}

func TestQuote(t *testing.T) {
	if got := quote("a`b"); got != "`a\\`b`" {
		t.Fatal(got)
	}
	if got := quoteString("it's"); got != `'it\'s'` {
		t.Fatal(got)
	}
	if got := placeholders(3); got != "(?, ?, ?)" {
		t.Fatal(got)
	}
}
