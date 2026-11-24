//go:build integration

package state

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestUnfinishedDDL: distributed DDL of the database that the hosts are still running is
// found in Keeper and waited for; the DDL of another database is not; a queue path that
// is not in Keeper is an error, not an empty queue.
func TestUnfinishedDDL(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("needs cluster topology")
	}
	db := chtest.Database(t, env)
	var name string
	if err := db.QueryRowContext(t.Context(), "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	st := New(db, Config{Database: name, Cluster: env.Cluster})
	// A task each host runs for about 4 s, sent without waiting for it.
	slow := func(table, database string) {
		t.Helper()
		ctx := clickhouse.Context(t.Context(), clickhouse.WithSettings(clickhouse.Settings{
			CommentSetting: marker{Tool: markerTool, Database: database}.String(), OutputModeSetting: "none", "distributed_ddl_task_timeout": 0,
			"function_sleep_max_microseconds_per_block": 10_000_000,
		}))
		if _, err := db.ExecContext(ctx, "CREATE TABLE "+table+" ON CLUSTER '"+env.Cluster+"' ENGINE = Memory "+
			"AS SELECT sleepEachRow(1) AS x FROM numbers(4) SETTINGS max_block_size = 4"); err != nil {
			t.Fatal(err)
		}
	}
	slow("t_other", "another_database")
	slow("t_slow", name)
	tasks, err := st.UnfinishedDDL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) == 0 {
		t.Fatal("no unfinished task found right after the DDL was sent")
	}
	for _, task := range tasks {
		if task.Status != "Active" && task.Status != "Inactive" {
			t.Errorf("task %+v: status", task)
		}
		if task.Query == "" || !strings.Contains(task.Query, "t_slow") {
			t.Errorf("task %+v: not the DDL of the database", task)
		}
	}
	if err := st.AwaitDDL(t.Context(), time.Minute, 200*time.Millisecond, nil); err != nil {
		t.Fatalf("wait for the DDL: %v", err)
	}
	if tasks, err := st.UnfinishedDDL(t.Context()); err != nil || len(tasks) != 0 {
		t.Fatalf("after the wait: %+v %v", tasks, err)
	}

	st.cfg.DDLQueue = "/clickhouse/no_such_queue"
	if _, err := st.UnfinishedDDL(t.Context()); !errors.Is(err, ErrDDLQueue) {
		t.Fatalf("a queue path not in Keeper: %v, want ErrDDLQueue", err)
	}
}
