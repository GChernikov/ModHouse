//go:build integration

package state_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/state"
)

// Contenders racing for a stale lock: one takes it over at a time — the delete of the
// stale row, the heartbeat and the release run in KeeperMap's strict mode, so that a
// contender that read the stale row never deletes the row of the run that took it
// first (docs/research/SOURCE_INSIGHTS.md, A1).
func TestStaleLockRace(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("the Keeper lock needs cluster topology")
	}
	db := chtest.Database(t, env)
	ctx := t.Context()
	var name string
	if err := db.QueryRowContext(ctx, "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	cfg := state.Config{
		Tables: state.Tables{Versions: "v", Repeatables: "r", Lock: "l"}, Database: name, Cluster: env.Cluster,
	}
	st := state.New(db, cfg)
	if err := st.EnsureLockTable(ctx, "/modhouse"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO l VALUES ('migrate', 'crashed', now64(3) - INTERVAL 1 MINUTE, "+
		"now64(3) - INTERVAL 1 MINUTE)"); err != nil {
		t.Fatal(err)
	}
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
		// The next round starts from a stale row again.
		if _, err := db.ExecContext(ctx, "INSERT INTO l VALUES ('migrate', 'crashed', now64(3) - INTERVAL 1 MINUTE, "+
			"now64(3) - INTERVAL 1 MINUTE)"); err != nil {
			t.Fatal(err)
		}
	}
}
