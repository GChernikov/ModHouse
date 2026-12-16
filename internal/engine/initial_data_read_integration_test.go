//go:build integration

package engine

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chtest"
)

func TestInitialDataReadOverflow(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single-server initial data")
	}
	db := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE journal (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS index_granularity = 8",
		"INSERT INTO journal SELECT number FROM numbers(1000)",
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(db, fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := clickhouse.Context(t.Context(), clickhouse.WithSettings(clickhouse.Settings{
		"max_rows_to_read": 10, "read_overflow_mode": "break",
		"max_block_size": 8, "max_threads": 1,
	}))
	if data, err := e.readInitialData(ctx, "journal"); err == nil || !strings.Contains(err.Error(), "read rows") {
		t.Fatalf("expected read overflow error, got %d bytes of data, error %v", len(data), err)
	}
}
