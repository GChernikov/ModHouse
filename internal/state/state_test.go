package state

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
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
	if err != nil || s[OutputModeSetting] != "throw" || s["distributed_ddl_task_timeout"] != "300" ||
		s["alter_sync"] != 2 || s["database_atomic_wait_for_drop_and_detach_synchronously"] != 1 {
		t.Fatalf("cluster: %v %v", s, err)
	}
	if s, _ := DDLSettings(true, map[string]string{"alter_sync": "3"}); s["alter_sync"] != "3" {
		t.Fatalf("alter_sync configured: %v", s)
	}
	if s, _ := DDLSettings(false, nil); len(s) != 1 || s["database_atomic_wait_for_drop_and_detach_synchronously"] != 1 {
		t.Fatalf("single: %v", s)
	}
	if _, err := DDLSettings(true, map[string]string{OutputModeSetting: "none"}); !errors.Is(err, ErrOutputModeOverride) {
		t.Fatalf("override: %v", err)
	}
	if _, err := DDLSettings(true, map[string]string{OutputModeSetting: "throw"}); err != nil {
		t.Fatalf("explicit throw: %v", err)
	}
}

func TestPlaceholders(t *testing.T) {
	if got := placeholders(3); got != "(?, ?, ?)" {
		t.Fatal(got)
	}
}

func TestRetryKeeper(t *testing.T) {
	keeperBackoff = time.Millisecond
	keeper := &clickhouse.Exception{Code: codeKeeperException, Message: "Transaction failed (No node)"}
	other := &clickhouse.Exception{Code: 60, Message: "Unknown table"}
	for name, tc := range map[string]struct {
		errs  []error
		calls int
		want  error
	}{
		"ok":                   {errs: []error{nil}, calls: 1},
		"keeper then ok":       {errs: []error{keeper, keeper, nil}, calls: 3},
		"other is not retried": {errs: []error{other, nil}, calls: 1, want: other},
		"keeper every time": {
			errs: append(slices.Repeat([]error{keeper}, keeperRetries), nil), calls: keeperRetries, want: keeper,
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			err := retryKeeper(t.Context(), func() error {
				calls++

				return tc.errs[calls-1]
			})
			if calls != tc.calls || !errors.Is(err, tc.want) {
				t.Fatalf("calls %d, err %v; want %d, %v", calls, err, tc.calls, tc.want)
			}
		})
	}
}
