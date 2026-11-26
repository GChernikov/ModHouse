package state

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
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
	s, err := DDLSettings(true, false, map[string]string{"distributed_ddl_task_timeout": "300"})
	if err != nil || s[OutputModeSetting] != "throw" || s["distributed_ddl_task_timeout"] != "300" ||
		s["alter_sync"] != 2 || s["database_atomic_wait_for_drop_and_detach_synchronously"] != 1 {
		t.Fatalf("cluster: %v %v", s, err)
	}
	if c, _ := DDLSettings(true, false, map[string]string{"alter_sync": "3"}); c["alter_sync"] != "3" {
		t.Fatalf("alter_sync configured: %v", c)
	}
	if one, _ := DDLSettings(false, false, nil); len(one) != 1 ||
		one["database_atomic_wait_for_drop_and_detach_synchronously"] != 1 {
		t.Fatalf("single: %v", one)
	}
	if _, err := DDLSettings(true, false, map[string]string{OutputModeSetting: "none"}); !errors.Is(err, ErrOutputModeOverride) {
		t.Fatalf("override: %v", err)
	}
	if _, err := DDLSettings(true, false, map[string]string{OutputModeSetting: "throw"}); err != nil {
		t.Fatalf("explicit throw: %v", err)
	}
	s, err = DDLSettings(true, true, nil)
	if err != nil || s[OutputModeSetting] != "throw_only_active" || s["alter_sync"] != 2 {
		t.Fatalf("replicated: %v %v", s, err)
	}
	if _, err := DDLSettings(true, true, map[string]string{OutputModeSetting: "throw"}); !errors.Is(err,
		ErrOutputModeOverride) {
		t.Fatalf("replicated, throw: %v", err)
	}
}

func TestPlaceholders(t *testing.T) {
	if got := placeholders(3); got != "(?, ?, ?)" {
		t.Fatal(got)
	}
}

func TestRetryKeeper(t *testing.T) {
	keeperBackoff, keeperBudget = time.Millisecond, 50*time.Millisecond
	keeper := &clickhouse.Exception{Code: chsql.KeeperException, Message: "Transaction failed (No node)"}
	other := &clickhouse.Exception{Code: 60, Message: "Unknown table"}
	for name, tc := range map[string]struct {
		errs []error // then Keeper errors
		// calls is the number of calls; 0: more than one, until the budget is spent
		calls int
		want  error
	}{
		"ok":                   {errs: []error{nil}, calls: 1},
		"keeper then ok":       {errs: []error{keeper, keeper, nil}, calls: 3},
		"other is not retried": {errs: []error{other, nil}, calls: 1, want: other},
		"keeper every time":    {want: keeper},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			err := retryKeeper(t.Context(), func() error {
				calls++
				if calls > len(tc.errs) {
					return keeper
				}

				return tc.errs[calls-1]
			})
			if (tc.calls > 0 && calls != tc.calls) || (tc.calls == 0 && calls < 2) || !errors.Is(err, tc.want) {
				t.Fatalf("calls %d, err %v; want %d, %v", calls, err, tc.calls, tc.want)
			}
		})
	}
}

// TestParseDDLEntry: the text of a queue entry as Keeper keeps it (version 5, 25.5): the
// query unescaped, the hosts, the marker of the database from the log_comment among other
// settings; another database, another tool or no marker is not ours.
func TestParseDDLEntry(t *testing.T) {
	entry := func(settings string) string {
		return "version: 6\n" +
			"query: CREATE TABLE IF NOT EXISTS db.t UUID \\'bb17\\' ON CLUSTER c (`x` UInt8) ENGINE = Memory\n" +
			"hosts: ['ch1:9000','ch2:9000']\n" +
			"initiator: ch1:9000\n" +
			"settings: " + settings + "\n" +
			"tracing: 00000000-0000-0000-0000-000000000000\n0\n\n0\ninitial_query_id: d03b\n"
	}
	e, ok := parseDDLEntry(entry(`alter_sync = 2, log_comment = '{"tool":"modhouse","database":"db","file":"a/b.sql"}'`), "db")
	if !ok {
		t.Fatal("not recognized as an entry of db")
	}
	if want := "CREATE TABLE IF NOT EXISTS db.t UUID 'bb17' ON CLUSTER c (`x` UInt8) ENGINE = Memory"; e.query != want {
		t.Errorf("query %q, want %q", e.query, want)
	}
	if !slices.Equal(e.hosts, []string{"ch1:9000", "ch2:9000"}) {
		t.Errorf("hosts %q", e.hosts)
	}
	for _, settings := range []string{
		`log_comment = '{"tool":"modhouse","database":"other"}'`,
		`log_comment = '{"tool":"other","database":"db"}'`,
		`alter_sync = 2`,
		`log_comment = 'not json'`,
	} {
		if _, ok := parseDDLEntry(entry(settings), "db"); ok {
			t.Errorf("%s: recognized as an entry of db", settings)
		}
	}
	quoted := `log_comment = '{"tool":"modhouse","database":"it\'s"}'`
	if _, ok := parseDDLEntry(entry(quoted), "it's"); !ok {
		t.Error("a database with a quote is not recognized")
	}
}

func TestCheckLock(t *testing.T) {
	if err := CheckLock(t.Context()); err != nil {
		t.Fatalf("no lock: %v", err)
	}
	lctx, cancel := context.WithCancelCause(t.Context())
	l := &Lock{ttl: time.Minute, cancel: cancel, confirmed: time.Now()}
	ctx := context.WithValue(lctx, lockKey{}, l)
	l.ctx = ctx
	if err := CheckLock(ctx); err != nil || ctx.Err() != nil {
		t.Fatalf("fresh: %v, %v", err, ctx.Err())
	}
	// No heartbeat confirmed for the TTL (the process was paused): the run stops.
	l.confirm(time.Now().Add(-time.Minute))
	if err := CheckLock(ctx); !errors.Is(err, ErrLockLost) || !errors.Is(context.Cause(ctx), ErrLockExpired) {
		t.Fatalf("expired: %v, cause %v", err, context.Cause(ctx))
	}
	// A lock lost before stays lost, also behind context.WithoutCancel (the context of the
	// best-effort events): Record writes nothing.
	l.confirm(time.Now())
	if err := CheckLock(context.WithoutCancel(ctx)); !errors.Is(err, ErrLockExpired) {
		t.Fatalf("lost: %v", err)
	}
}

// TestRecordContext: a write of the journal under a lock lasts as long as the lock holds,
// longer than its TTL while the heartbeat confirms it; without a lock, recordTimeout.
func TestRecordContext(t *testing.T) {
	ctx, cancel := recordContext(t.Context())
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > recordTimeout {
		t.Fatalf("no lock: deadline %v, %v", d, ok)
	}
	cancel()

	lctx, lcancel := context.WithCancelCause(t.Context())
	defer lcancel(nil)
	l := &Lock{ttl: 2 * time.Second, cancel: lcancel, confirmed: time.Now()}
	lctx = context.WithValue(lctx, lockKey{}, l)
	l.ctx = lctx
	ctx, cancel = recordContext(lctx)
	defer cancel()
	for range 6 { // the heartbeat confirms the lock: the write goes on past the TTL
		time.Sleep(500 * time.Millisecond)
		l.confirm(time.Now())
		if ctx.Err() != nil {
			t.Fatal("canceled while the lock holds")
		}
	}
	l.confirm(time.Now().Add(-3 * time.Second)) // no heartbeat for the TTL
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("not canceled when the lock stopped holding")
	}
}
