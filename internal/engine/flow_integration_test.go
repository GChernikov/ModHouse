//go:build integration

package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// The flow tests (docs/ROADMAP.md, H13a): a fresh install loses nothing of the data
// waiting in a streaming source, and the facts of the server it relies on. The source is
// FileLog over JSONEachRow files the test writes into user_files of the server (shared by
// the replicas of the cluster topology): a lazy streaming engine, like Kafka it reads only
// once its views are ready, with no broker to run.

// userFiles is user_files_path of the test servers.
const userFiles = "/var/lib/clickhouse/user_files/"

// flowRows is the number of rows of a backlog, in flowFiles files.
const (
	flowRows  = 30000
	flowFiles = 3
)

// backlogDir returns the directory of the files of database db, relative to user_files,
// created on the server with an empty file: a FileLog table needs it to exist.
func backlogDir(t *testing.T, db *sql.DB) string {
	t.Helper()
	dir := "flows/" + dbName(t, db)
	execOK(t, db, fmt.Sprintf("INSERT INTO FUNCTION file('%s/0.jsonl', 'JSONEachRow') SELECT toUInt64(0) AS id WHERE 0", dir))

	return dir
}

// writeBacklog writes the rows of a backlog into dir: flowFiles files, so the source
// reads them in several blocks.
func writeBacklog(t *testing.T, db *sql.DB, dir string) {
	t.Helper()
	per := flowRows / flowFiles
	for i := range flowFiles {
		execOK(t, db, fmt.Sprintf("INSERT INTO FUNCTION file('%s/%d.jsonl', 'JSONEachRow') "+
			"SELECT number AS id, concat('k', toString(number %% 7)) AS s, number %% 100 AS amount "+
			"FROM numbers(%d, %d)", dir, i+1, i*per, per))
	}
}

// flowFS is a pipeline in two modules: src reads the stream (FileLog events → MV → raw),
// agg depends on src and aggregates raw (an MV into an AggregatingMergeTree) and
// refreshes a total from it (an RMV). Order C creates mv_events, the only view of the
// stream, after everything else.
func flowFS(env chtest.Env) fstest.MapFS {
	files := map[string]string{
		"src/schema/events.sql": "CREATE TABLE IF NOT EXISTS events@on (id UInt64, s String, amount UInt64) " +
			"ENGINE = FileLog('${BACKLOG_DIR}', 'JSONEachRow')",
		"src/schema/raw.sql": "CREATE TABLE IF NOT EXISTS raw@on (id UInt64, s String, amount UInt64) " +
			"ENGINE = MergeTree ORDER BY id",
		"src/schema/mv_events.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv_events@on TO raw AS " +
			"SELECT id, s, amount FROM events",
		"agg/schema/daily.sql": "CREATE TABLE IF NOT EXISTS daily@on (s String, total AggregateFunction(sum, UInt64), " +
			"n AggregateFunction(count)) ENGINE = AggregatingMergeTree ORDER BY s",
		"agg/schema/mv_daily.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv_daily@on TO daily AS " +
			"SELECT s, sumState(amount) AS total, countState() AS n FROM raw GROUP BY s",
		"agg/schema/top.sql": "CREATE TABLE IF NOT EXISTS top@on (s String, total UInt64) ENGINE = MergeTree ORDER BY s",
		"agg/schema/rmv_top.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS rmv_top REFRESH EVERY 1 HOUR TO top AS " +
			"SELECT s, sum(amount) AS total FROM raw GROUP BY s",
	}
	out := fstest.MapFS{"agg/module.yaml": file("depends_on: [src]\n")}
	for p, sql := range files {
		out[p] = file(env.SQL(sql))
	}

	return out
}

// flowTables are the tables of flowFS that hold data.
var flowTables = []string{"raw", "daily", "top"}

// flowEngine connects an Engine to db with the backlog directory dir.
func flowEngine(t *testing.T, env chtest.Env, db *sql.DB, fsys fstest.MapFS, dir string) *engine.Engine {
	t.Helper()

	return testEngine(t, env, db, fsys, engine.WithVars(engine.Vars{
		"CH_DB": dbName(t, db), "BACKLOG_DIR": userFiles + dir + "/",
	}))
}

// TestBacklog: a backlog waits in the stream before a fresh install (B), or arrives after
// it (A, everything built): every table holds the same data. The control installs src
// alone and lets it consume the backlog before agg exists: daily misses it, so the
// comparison can fail.
func TestBacklog(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()

	a := chtest.Database(t, env)
	dirA := backlogDir(t, a)
	fsys := withLocks(t, env, flowFS(env), func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return flowEngine(t, env, db, fsys, dirA)
	})
	if _, err := flowEngine(t, env, a, fsys, dirA).Install(ctx); err != nil {
		t.Fatalf("install A: %v", err)
	}
	writeBacklog(t, a, dirA)
	settle(t, a)

	b := chtest.Database(t, env)
	dirB := backlogDir(t, b)
	writeBacklog(t, b, dirB)
	if _, err := flowEngine(t, env, b, fsys, dirB).Install(ctx); err != nil {
		t.Fatalf("install B: %v", err)
	}
	settle(t, b)
	if d := dataDiff(t, a, b, flowTables); d != "" {
		t.Errorf("a backlog before a fresh install changes the data:\n%s", d)
	}

	c := chtest.Database(t, env)
	dirC := backlogDir(t, c)
	writeBacklog(t, c, dirC)
	if _, err := flowEngine(t, env, c, fsys, dirC).Install(ctx, engine.Modules("src")); err != nil {
		t.Fatalf("install src into C: %v", err)
	}
	waitRows(t, c, "raw")
	if _, err := flowEngine(t, env, c, fsys, dirC).Install(ctx); err != nil {
		t.Fatalf("install C: %v", err)
	}
	settle(t, c)
	if d := dataDiff(t, a, c, flowTables); d == "" {
		t.Error("control: the stream consumed before agg was installed, yet the data is the same")
	} else {
		t.Logf("control differs, as it must:\n%s", d)
	}
}

// settle waits until the stream is read to its end and refreshes the RMV.
func settle(t *testing.T, db *sql.DB) {
	t.Helper()
	waitRows(t, db, "raw")
	execOK(t, db, "SYSTEM REFRESH VIEW rmv_top")
	execOK(t, db, "SYSTEM WAIT VIEW rmv_top")
}

// waitRows waits until table has the rows of a backlog.
func waitRows(t *testing.T, db *sql.DB, table string) {
	t.Helper()
	var got uint64
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if err := db.QueryRowContext(context.Background(), "SELECT count() FROM "+table).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == flowRows {
			return
		}
	}
	t.Fatalf("%s has %d rows, want %d", table, got, flowRows)
}

// dataDiff compares the data of tables in a and b, "" when it is the same: rows as
// text, aggregate states finalized, merging engines read FINAL, in sorted order (the
// blocks a stream is read in differ between runs).
func dataDiff(t *testing.T, a, b *sql.DB, tables []string) string {
	t.Helper()
	var out strings.Builder
	for _, table := range tables {
		ra, rb := tableRows(t, a, table), tableRows(t, b, table)
		if strings.Join(ra, "\n") == strings.Join(rb, "\n") {
			continue
		}
		fmt.Fprintf(&out, "%s: %d rows and %d rows", table, len(ra), len(rb))
		for i := range max(len(ra), len(rb)) {
			x, y := at(ra, i), at(rb, i)
			if x != y {
				fmt.Fprintf(&out, ", first difference at row %d: %s vs %s", i+1, x, y)

				break
			}
		}
		out.WriteString("\n")
	}

	return out.String()
}

func at(rows []string, i int) string {
	if i < len(rows) {
		return rows[i]
	}

	return "(none)"
}

// arbitrary reports whether a column outside the sorting key of a table of the engine
// holds the value of any of the rows of a key once they are merged (ClickHouse
// documents it so): a SummingMergeTree column that is not summed (not a number), an
// AggregatingMergeTree column without an aggregate function. Which row it is depends on
// the order of the rows within a part, so the column is not compared.
func arbitrary(engine, typ string) bool {
	switch strings.TrimPrefix(engine, "Replicated") {
	case "SummingMergeTree":
		return !numericRe.MatchString(typ)
	case "AggregatingMergeTree":
		return !strings.HasPrefix(typ, "AggregateFunction(") && !strings.HasPrefix(typ, "SimpleAggregateFunction(")
	default:
		return false
	}
}

var numericRe = regexp.MustCompile(`^(Nullable\()?(U?Int\d+|Float\d+|Decimal\d*\(|BFloat16)`)

// tableRows returns the rows of table as text, sorted; columns that are arbitrary
// after a merge are left out.
func tableRows(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	ctx := context.Background()
	var engine string
	if err := db.QueryRowContext(ctx, "SELECT engine FROM system.tables WHERE database = currentDatabase() AND name = ?",
		table).Scan(&engine); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	rows, err := db.QueryContext(ctx, "SELECT name, type, is_in_sorting_key FROM system.columns "+
		"WHERE database = currentDatabase() AND table = ? ORDER BY position", table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var (
			name, typ string
			key       uint8
		)
		if err := rows.Scan(&name, &typ, &key); err != nil {
			t.Fatal(err)
		}
		if key == 0 && arbitrary(engine, typ) {
			continue
		}
		c := "`" + name + "`"
		if strings.HasPrefix(typ, "AggregateFunction(") {
			c = "finalizeAggregation(" + c + ")"
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	final := ""
	if strings.HasSuffix(engine, "MergeTree") && strings.TrimPrefix(engine, "Replicated") != "MergeTree" {
		final = " FINAL"
	}
	// One thread: FINAL keeps one of the rows of a key for the columns it does not sum or
	// aggregate, and with several threads which one varies from read to read.
	q := fmt.Sprintf("SELECT toString(tuple(%s)) AS r FROM %s%s ORDER BY r SETTINGS max_threads = 1, max_final_threads = 1",
		strings.Join(cols, ", "), table, final)
	res, err := db.QueryContext(ctx, q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer res.Close()
	var out []string
	for res.Next() {
		var r string
		if err := res.Scan(&r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestStreamFacts: the facts of the server behind order C and rule one_view_per_stream
// (docs/research/SERVER_FACTS.md, addendum "streams and their views", H13a), on objects
// of the connected server only.
func TestStreamFacts(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	stream := func(t *testing.T) *sql.DB {
		t.Helper()
		db := chtest.Database(t, env)
		dir := backlogDir(t, db)
		writeBacklog(t, db, dir)
		execOK(t, db, "CREATE TABLE src (id UInt64, s String, amount UInt64) ENGINE = FileLog('"+userFiles+dir+
			"/', 'JSONEachRow')")
		for _, q := range []string{"t1", "t2"} {
			execOK(t, db, "CREATE TABLE "+q+" (id UInt64) ENGINE = MergeTree ORDER BY id")
		}

		return db
	}
	// gate closes a stream: a view whose target is gone.
	gate := func(t *testing.T, db *sql.DB, source string) {
		t.Helper()
		execOK(t, db, "CREATE TABLE gate_t (id UInt64) ENGINE = Null")
		execOK(t, db, "CREATE MATERIALIZED VIEW gate TO gate_t AS SELECT id FROM "+source+" WHERE 0")
		execOK(t, db, "DROP TABLE gate_t SYNC")
	}

	// Rule stream_errors: a view over a stream in error mode stream that does not read
	// _error writes a row of default values for each bad message.
	t.Run("in error mode stream a bad message reaches a view as a row of defaults", func(t *testing.T) {
		t.Parallel()
		db := chtest.Database(t, env)
		dir := backlogDir(t, db)
		execOK(t, db, "INSERT INTO FUNCTION file('"+dir+"/1.jsonl', 'LineAsString') "+
			`VALUES ('{"id":5,"s":"x"}'), ('not json')`)
		execOK(t, db, "CREATE TABLE src (id UInt64, s String) ENGINE = FileLog('"+userFiles+dir+
			"/', 'JSONEachRow') SETTINGS handle_error_mode = 'stream'")
		execOK(t, db, "CREATE TABLE t (id UInt64, s String) ENGINE = MergeTree ORDER BY id")
		execOK(t, db, "CREATE MATERIALIZED VIEW v TO t AS SELECT id, s FROM src")
		for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if chtest.Scalar[uint64](t, db, "SELECT count() FROM t") >= 2 {
				break
			}
		}
		got := chtest.Strings(t, db, "SELECT concat(toString(id), ':', s) FROM t ORDER BY id")
		if want := []string{"0:", "5:x"}; !slices.Equal(got, want) {
			t.Errorf("rows %q, want %q", got, want)
		}
	})

	// Rule stream_errors advises coalesce(_error, '') = '': _error of FileLog is NULL for a
	// good message, so _error = '' drops it. JSONAsString only matches the braces: a
	// message with an unbalanced inside is a good one, several objects or an array of them
	// are a row each, a text that is no object is an error with the message in _raw_record.
	t.Run("JSONAsString in error mode stream: _error NULL for a good message, braces only", func(t *testing.T) {
		t.Parallel()
		db := chtest.Database(t, env)
		dir := backlogDir(t, db)
		execOK(t, db, "INSERT INTO FUNCTION file('"+dir+"/1.jsonl', 'LineAsString') "+
			`VALUES ('{"id":5}'), ('not json'), ('{"a":1}{"a":2}'), ('[{"b":1},{"b":2}]'), ('{"c": }')`)
		execOK(t, db, "CREATE TABLE src (m String) ENGINE = FileLog('"+userFiles+dir+
			"/', 'JSONAsString') SETTINGS handle_error_mode = 'stream'")
		execOK(t, db, "CREATE TABLE t (m String, raw String, eq UInt8) ENGINE = MergeTree ORDER BY m")
		execOK(t, db, "CREATE MATERIALIZED VIEW v TO t AS SELECT m, coalesce(_raw_record, '') AS raw, "+
			"ifNull(_error = '', 0) AS eq FROM src WHERE coalesce(_error, '') = '' OR _raw_record != ''")
		for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if chtest.Scalar[uint64](t, db, "SELECT count() FROM t") >= 7 {
				break
			}
		}
		got := chtest.Strings(t, db, "SELECT concat(m, '|', raw, '|', toString(eq)) FROM t ORDER BY m, raw")
		want := []string{
			"|not json|0", `{"a":1}||0`, `{"a":2}||0`, `{"b":1}||0`, `{"b":2}||0`, `{"c": }||0`,
			`{"id":5}||0`,
		}
		if !slices.Equal(got, want) {
			t.Errorf("rows %q, want %q", got, want)
		}
	})

	t.Run("a stream starts with its first view; a view created later misses what it read", func(t *testing.T) {
		t.Parallel()
		db := stream(t)
		execOK(t, db, "CREATE MATERIALIZED VIEW v1 TO t1 AS SELECT id FROM src")
		waitRows(t, db, "t1")
		execOK(t, db, "CREATE MATERIALIZED VIEW v2 TO t2 AS SELECT id FROM src")
		time.Sleep(2 * time.Second)
		if n := chtest.Scalar[uint64](t, db, "SELECT count() FROM t2"); n != 0 {
			t.Errorf("the view created after the stream was read got %d rows", n)
		}
	})

	t.Run("a view without its target holds the stream", func(t *testing.T) {
		t.Parallel()
		db := stream(t)
		gate(t, db, "src")
		execOK(t, db, "CREATE MATERIALIZED VIEW v1 TO t1 AS SELECT id FROM src")
		time.Sleep(3 * time.Second)
		execOK(t, db, "CREATE MATERIALIZED VIEW v2 TO t2 AS SELECT id FROM src")
		if n := chtest.Scalar[uint64](t, db, "SELECT count() FROM t1"); n != 0 {
			t.Fatalf("the stream was read while a view had no target: %d rows", n)
		}
		execOK(t, db, "DROP VIEW gate SYNC")
		waitRows(t, db, "t1")
		waitRows(t, db, "t2")
	})

	t.Run("a view without its target fails every insert into its source", func(t *testing.T) {
		t.Parallel()
		db := chtest.Database(t, env)
		execOK(t, db, "CREATE TABLE s (id UInt64) ENGINE = MergeTree ORDER BY id")
		gate(t, db, "s")
		_, err := db.ExecContext(t.Context(), "INSERT INTO s VALUES (1)")
		if code := exceptionCode(err); code != 60 {
			t.Errorf("insert into a source whose view has no target: want code 60, got %v", err)
		}
	})

	// RENAME differs by release: up to 26.3 the view stays at the name (a new table s
	// fires it), on 26.10 its edge moves to s_old while its query still reads s, and
	// neither table fires it. On no release does the renamed table feed the view.
	t.Run("EXCHANGE and CREATE OR REPLACE keep the views at the name, RENAME loses them", func(t *testing.T) {
		t.Parallel()
		db := chtest.Database(t, env)
		for _, q := range []string{
			"CREATE TABLE s (id UInt64) ENGINE = MergeTree ORDER BY id",
			"CREATE TABLE s_new (id UInt64) ENGINE = MergeTree ORDER BY id",
			"CREATE TABLE t1 (id UInt64) ENGINE = MergeTree ORDER BY id",
			"CREATE MATERIALIZED VIEW v TO t1 AS SELECT id FROM s",
			"EXCHANGE TABLES s AND s_new",
			"INSERT INTO s VALUES (1)",
			"CREATE OR REPLACE TABLE s (id UInt64) ENGINE = MergeTree ORDER BY id",
			"INSERT INTO s VALUES (2)",
			"RENAME TABLE s TO s_old",
			"INSERT INTO s_old VALUES (3)",
			"CREATE TABLE s (id UInt64) ENGINE = MergeTree ORDER BY id",
			"INSERT INTO s VALUES (4)",
		} {
			execOK(t, db, q)
		}
		got := strings.Join(tableRows(t, db, "t1"), " ")
		if !strings.HasPrefix(got, "(1) (2)") || strings.Contains(got, "(3)") {
			t.Errorf("the view got %s, want (1) (2) (from s after EXCHANGE and CREATE OR REPLACE) and not (3) "+
				"(from the renamed s_old)", got)
		}
		t.Logf("ClickHouse %s: after RENAME of its source the view gets %q from a new table of the old name",
			chtest.Scalar[string](t, db, "SELECT version()"), strings.TrimSpace(strings.TrimPrefix(got, "(1) (2)")))
	})
}

// exceptionCode is the code of the ClickHouse exception in err, 0 for none.
func exceptionCode(err error) int32 {
	var ex *clickhouse.Exception
	if !errors.As(err, &ex) {
		return 0
	}

	return ex.Code
}
