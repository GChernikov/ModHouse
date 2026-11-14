//go:build integration

package engine_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// levelsFS is a module of three levels: six tables, a view over each of three of them,
// a view over two of those views. levels gives the level of every object.
func levelsFS(env chtest.Env) (fstest.MapFS, map[string]int) {
	fsys := fstest.MapFS{}
	levels := map[string]int{}
	add := func(name, sql string, level int) {
		fsys["core/schema/"+name+".sql"] = file(env.SQL(sql))
		levels[name] = level
	}
	for i := 1; i <= 6; i++ {
		add(fmt.Sprintf("t%d", i), fmt.Sprintf("CREATE TABLE IF NOT EXISTS t%d @on (a UInt8) ENGINE = @replicated(t%[1]d) "+
			"ORDER BY a", i), 1)
	}
	for i := 1; i <= 3; i++ {
		add(fmt.Sprintf("v%d", i), fmt.Sprintf("CREATE VIEW IF NOT EXISTS v%d @on AS SELECT a FROM t%[1]d", i), 2)
	}
	add("w", "CREATE VIEW IF NOT EXISTS w @on AS SELECT a FROM v1 UNION ALL SELECT a FROM v2", 3)

	return fsys, levels
}

func levelsEngine(t *testing.T, env chtest.Env, db *sql.DB, fsys fstest.MapFS, parallel int) *engine.Engine {
	t.Helper()

	// The odd server profile turns log_queries off; the test reads query_log.
	topology := engine.Topology{Settings: map[string]string{"log_queries": "1"}}
	if env.IsCluster() {
		topology.Cluster, topology.InsertQuorum = "{cluster}", 2
	}

	return testEngine(t, env, db, fsys, engine.WithParallel(parallel), engine.WithTopology(topology))
}

// A fresh install creates the objects of one level at a time: every statement of a
// level starts after every statement of the level before it has finished
// (system.query_log of the server modhouse is connected to).
func TestParallelInstallByLevels(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	fsys, levels := levelsFS(env)
	fsys = withLocks(t, env, fsys, func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return levelsEngine(t, env, db, fsys, 1)
	})
	db := chtest.Database(t, env)
	install(t, levelsEngine(t, env, db, fsys, 4))
	want(t, "tables", len(chtest.Strings(t, db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
		"AND name NOT LIKE 'modhouse%'")), len(levels))

	execOK(t, db, "SYSTEM FLUSH LOGS")
	rows, err := db.QueryContext(t.Context(), `SELECT JSONExtractString(log_comment, 'file'),
    query_start_time_microseconds, event_time_microseconds
FROM system.query_log
WHERE type = 'QueryFinish' AND is_initial_query AND current_database = currentDatabase()
    AND JSONExtractString(log_comment, 'database') = currentDatabase()
    AND startsWith(JSONExtractString(log_comment, 'file'), 'core/schema/')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type span struct{ start, end time.Time }
	first := map[int]time.Time{} // the first start of a level
	last := map[int]time.Time{}  // the last end of a level
	n := 0
	for rows.Next() {
		var f string
		var s span
		if err := rows.Scan(&f, &s.start, &s.end); err != nil {
			t.Fatal(err)
		}
		l := levels[strings.TrimSuffix(strings.TrimPrefix(f, "core/schema/"), ".sql")]
		if v, ok := first[l]; !ok || s.start.Before(v) {
			first[l] = s.start
		}
		if s.end.After(last[l]) {
			last[l] = s.end
		}
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want(t, "statements in query_log", n, len(levels))
	for l := 2; l <= 3; l++ {
		if first[l].Before(last[l-1]) {
			t.Errorf("level %d started at %s, before level %d ended at %s", l, first[l].Format(time.StampMicro), l-1,
				last[l-1].Format(time.StampMicro))
		}
	}
}

// A failure in a level: the other objects of the level are created, nothing of the
// next level starts, and a re-run after the fix completes the install.
func TestParallelInstallFailureInLevel(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	fsys, levels := levelsFS(env)
	fsys = withLocks(t, env, fsys, func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return levelsEngine(t, env, db, fsys, 1)
	})
	good := fsys["core/schema/t3.sql"]
	// The engine stays (an unknown one would make t3 an initiator, in the tail).
	fsys["core/schema/t3.sql"] = file(env.SQL("CREATE TABLE IF NOT EXISTS t3 @on (a UInt8) ENGINE = @replicated(t3) " +
		"ORDER BY no_such_column"))
	db := chtest.Database(t, env)
	_, err := levelsEngine(t, env, db, fsys, 4).Install(context.Background())
	if err == nil || !strings.Contains(err.Error(), "core/schema/t3.sql") {
		t.Fatalf("install: %v, want the failure of t3", err)
	}
	objects := func() []string {
		return chtest.Strings(t, db, "SELECT name FROM system.tables WHERE database = currentDatabase() "+
			"AND name NOT LIKE 'modhouse%' ORDER BY name")
	}
	want(t, "objects after the failure", objects(), []string{"t1", "t2", "t4", "t5", "t6"})

	fsys["core/schema/t3.sql"] = good
	install(t, levelsEngine(t, env, db, fsys, 4))
	want(t, "objects after the re-run", len(objects()), len(levels))
}
