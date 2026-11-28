//go:build integration

package state_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/state"
)

// Contenders racing for a stale lock: one takes it over at a time. On a cluster the
// takeover of the stale row, the heartbeat and the release run in KeeperMap's strict
// mode, so that a contender that read the stale row never deletes the row of the run
// that took it first (docs/research/SERVER_FACTS.md, A1); on a single server only one
// contender creates the next generation.
func TestStaleLockRace(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	ctx := t.Context()
	var name string
	if err := db.QueryRowContext(ctx, "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	cfg := state.Config{Tables: state.Tables{Versions: "v", Lock: "l"}, Database: name}
	if env.IsCluster() {
		cfg.Cluster = env.Cluster
	}
	st := state.New(db, cfg)
	if err := st.EnsureLockTable(ctx, "/modhouse"); err != nil {
		t.Fatal(err)
	}
	crash(t, db, env.IsCluster())
	for round := range 3 {
		var (
			holders, most atomic.Int32
			wg            sync.WaitGroup
			errs          = make(chan error, 8)
		)
		for i := range 8 {
			wg.Go(func() {
				owner := fmt.Sprintf("run-%d-%d", round, i)
				lctx, l, err := st.AcquireLock(ctx, owner, state.LockConfig{
					TTL: 2 * time.Second, Timeout: time.Minute, Poll: 20 * time.Millisecond,
				})
				if err != nil {
					errs <- fmt.Errorf("%s: %w", owner, err)

					return
				}
				n := holders.Add(1)
				for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
				}
				time.Sleep(100 * time.Millisecond)
				holders.Add(-1)
				if lctx.Err() != nil {
					errs <- fmt.Errorf("%s lost the lock: %w", owner, context.Cause(lctx))
				}
				if err := l.Release(ctx); err != nil {
					errs <- fmt.Errorf("%s: %w", owner, err)
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		if most.Load() != 1 {
			t.Fatalf("round %d: %d runs held the lock at once", round, most.Load())
		}
		crash(t, db, env.IsCluster()) // the next round starts from a stale lock again
	}
}

// crash leaves the lock l held by a run that died a minute ago: a KeeperMap row on a
// cluster, the next generation on a single server.
func crash(t *testing.T, db *sql.DB, cluster bool) {
	t.Helper()
	ctx := t.Context()
	if cluster {
		exec(t, db, "INSERT INTO l VALUES ('migrate', 'crashed', now64(3) - INTERVAL 1 MINUTE, now64(3) - INTERVAL 1 MINUTE)")

		return
	}
	var n uint64
	if err := db.QueryRowContext(ctx, "SELECT max(toUInt64OrZero(substring(name, 4))) FROM system.tables "+
		"WHERE database = currentDatabase() AND startsWith(name, 'l_g')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	g := fmt.Sprintf("l_g%d", n+1)
	exec(t, db, "CREATE TABLE "+g+" (at DateTime64(3) DEFAULT now64(3), released UInt8 DEFAULT 0) "+
		"ENGINE = MergeTree ORDER BY tuple() COMMENT 'crashed'")
	exec(t, db, "INSERT INTO "+g+" (at) VALUES (now64(3) - INTERVAL 1 MINUTE)")
}

func exec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// The lock of a single server: its holder loses it to a newer generation and to a
// release by hand, a held one times out with its owner, and at rest one generation
// stays, released (STATE_TABLES.md, "Single server").
func TestGenerationLock(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("a cluster locks with KeeperMap")
	}
	db := chtest.Database(t, env)
	ctx := t.Context()
	st := state.New(db, state.Config{Tables: state.Tables{Versions: "v", Lock: "l"}})
	cfg := state.LockConfig{TTL: 3 * time.Second, Timeout: time.Second, Poll: 50 * time.Millisecond}
	tables := func() []string {
		return chtest.Strings(t, db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
			"AND startsWith(name, 'l_g') ORDER BY name")
	}

	lctx, l, err := st.AcquireLock(ctx, "a", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var timeout *state.LockTimeoutError
	if _, _, err := st.AcquireLock(ctx, "b", cfg); !errors.As(err, &timeout) || timeout.Owner != "a" {
		t.Fatalf("a held lock: want a timeout naming a, got %v", err)
	}
	if err := l.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if got := tables(); !slices.Equal(got, []string{"l_g1"}) {
		t.Fatalf("at rest: %v", got)
	}
	if lctx.Err() == nil {
		t.Fatal("the context of a released lock is not canceled")
	}

	lost := func(name string, take func()) {
		lctx, l, err := st.AcquireLock(ctx, name, cfg)
		if err != nil {
			t.Fatal(err)
		}
		take()
		select {
		case <-lctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the lock was not lost", name)
		}
		if err := state.CheckLock(lctx); !errors.Is(err, state.ErrLockLost) {
			t.Fatalf("%s: CheckLock %v", name, err)
		}
		if err := l.Release(ctx); err != nil {
			t.Fatalf("%s: the release of a lost lock: %v", name, err)
		}
	}
	// The run that took the lock released, the lock is taken over.
	lost("c", func() { crash(t, db, false) })
	lost("d", func() {
		got := tables()
		exec(t, db, "INSERT INTO "+got[len(got)-1]+" (released) VALUES (1)")
	})
}
