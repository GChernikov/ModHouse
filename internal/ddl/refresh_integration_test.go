//go:build integration

package ddl_test

import (
	"slices"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// TestRefreshWaitBounded: the probe waits for the first refresh of a view at most its
// timeout, also when the refresh runs much longer (a source that does not answer from
// the test server): the wait does not block on the refresh.
func TestRefreshWaitBounded(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	db := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE t (x UInt8) ENGINE = MergeTree ORDER BY x",
		// 100 blocks of one row, half a second each: the refresh runs for 50 s.
		"CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO t AS " +
			"SELECT sleepEachRow(0.5) AS x FROM numbers(100) SETTINGS max_block_size = 1",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	g, err := ddl.ReadGraph(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	probes := &ddl.Probes{DB: conn, Graph: g, RefreshTimeout: 2 * time.Second}
	if ps := probes.Refreshes(ctx); len(ps) != 0 {
		t.Fatalf("problems: %+v", ps)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("the wait took %s", d)
	}
}

// TestReplacementInProgress: the table the server makes while it replaces another (a refresh
// of a view) is no object of the database and is waited for; one that stays is listed.
func TestReplacementInProgress(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	const name = "_tmp_replace_4a63128a04297a6b_iaykreng454a637c"
	for _, tc := range []struct {
		name  string
		stays bool
	}{{"gone in a moment", false}, {"stays", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := chtest.Database(t, env)
			if _, err := db.ExecContext(ctx, "CREATE TABLE "+name+" (x UInt8) ENGINE = Memory"); err != nil {
				t.Fatal(err)
			}
			dropped := make(chan error, 1)
			if !tc.stays {
				go func() {
					time.Sleep(time.Second)
					_, err := db.ExecContext(ctx, "DROP TABLE "+name)
					dropped <- err
				}()
			}
			g, err := ddl.ReadGraph(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(g.Names(), name); got != tc.stays {
				t.Errorf("the graph has %s: %v, want %v", name, got, tc.stays)
			}
			tables, err := ddl.Tables(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(tables) > 0; got != tc.stays {
				t.Errorf("tables %+v, want one: %v", tables, tc.stays)
			}
			if !tc.stays {
				if err := <-dropped; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
