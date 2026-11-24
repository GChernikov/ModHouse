//go:build integration

package engine_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
)

// sent returns the statements of file the server received (by the file of the
// log_comment marker; a trailing ; dropped; reads of the state tables left out), in
// order, each with its setting
// database_atomic_wait_for_drop_and_detach_synchronously (one of the run's settings)
// and the run, section and number of its marker.
func (f *fixture) sent(t *testing.T, file string) [][3]string {
	t.Helper()
	f.exec(t, "SYSTEM FLUSH LOGS")
	rows, err := f.db.QueryContext(t.Context(), "SELECT query, "+
		"Settings['database_atomic_wait_for_drop_and_detach_synchronously'], "+
		"concat(JSONExtractString(log_comment, 'run'), ' ', JSONExtractString(log_comment, 'section'), ' ', "+
		"toString(JSONExtractUInt(log_comment, 'statement'))) FROM system.query_log "+
		"WHERE type = 'QueryFinish' AND is_initial_query AND JSONExtractString(log_comment, 'tool') = 'modhouse' "+
		"AND JSONExtractString(log_comment, 'database') = currentDatabase() "+
		"AND JSONExtractString(log_comment, 'file') = ? AND query NOT LIKE '%modhouse\\_%' "+
		"ORDER BY event_time_microseconds", file)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][3]string
	for rows.Next() {
		var q, s, m string
		if err := rows.Scan(&q, &s, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, [3]string{strings.TrimSuffix(q, ";"), s, m})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

// latest returns the error and duration of the latest event of an action of a version.
func (f *fixture) latest(t *testing.T, version int64, action string) (string, uint64) {
	t.Helper()
	var msg string
	var ms uint64
	if err := f.db.QueryRowContext(t.Context(), "SELECT error, duration_ms FROM modhouse_versions "+
		"WHERE version = ? AND action = ? ORDER BY event_at DESC LIMIT 1 SETTINGS select_sequential_consistency = 1",
		version, action).Scan(&msg, &ms); err != nil {
		t.Fatalf("%d %s: %v", version, action, err)
	}

	return msg, ms
}

// TestStatementsSentToTheServer: the server receives the statements of the lexer one by
// one, comments between them dropped, those inside kept; every statement carries the
// settings of the run and the marker of its file; goose's NO TRANSACTION and ENVSUB
// annotations change nothing.
func TestStatementsSentToTheServer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const path = "reports/migrations/20260104000000_split.sql"
	f.fs[path] = f.sql("-- +goose NO TRANSACTION\n-- +goose ENVSUB ON\n" +
		"CREATE TABLE IF NOT EXISTS s1%s (a UInt8) // not here;\n" +
		"ENGINE = MergeTree ORDER BY a; CREATE TABLE IF NOT EXISTS s2%[1]s (a UInt8) ENGINE = Memory COMMENT 'x;\n" +
		"y'; # two on a line;\n" +
		"/* a block;\n   comment */ SELECT 1 -- no ;\n" +
		"-- +goose StatementBegin\nSELECT 'in; a block'\n-- +goose StatementEnd\n")
	// Logged also where the profile does not (server config odd).
	topology := engine.Topology{Settings: map[string]string{"log_queries": "1"}}
	if f.env.IsCluster() {
		topology.Cluster, topology.InsertQuorum = "{cluster}", 2
	}
	run := engine.NewRunID()
	install(t, f.engine(t, engine.WithTopology(topology), engine.WithRunID(run)))

	on := f.env.OnCluster()
	want(t, "statements", f.sent(t, path), [][3]string{
		{"CREATE TABLE IF NOT EXISTS s1" + on + " (a UInt8) // not here;\nENGINE = MergeTree ORDER BY a", "1", run + " up 1"},
		{"CREATE TABLE IF NOT EXISTS s2" + on + " (a UInt8) ENGINE = Memory COMMENT 'x;\ny'", "1", run + " up 2"},
		{"SELECT 1", "1", run + " up 3"},
		{"SELECT 'in; a block'", "1", run + " up 4"},
	})
	// Schema files too, without a section.
	for _, p := range []string{"core/schema/01_table/users.sql"} {
		if got := f.sent(t, p); len(got) != 1 || got[0][1] != "1" || got[0][2] != run+"  1" {
			t.Errorf("%s: %v", p, got)
		}
	}
}

// TestMarkerOnEveryHost: the marker of a statement reaches what a failed run is read
// back from (docs/research/SERVER_FACTS.md, addendum of M2): query_log of every
// host that ran it, with a failure as ExceptionWhileProcessing and nothing of a statement
// never sent, and the entries of the distributed DDL queue. An ALTER of a replicated
// table ON CLUSTER is run by one replica of each shard: on the others its row may be
// missing. The database is a parameter: without the analyzer (25.5 under the profile
// odd) currentDatabase() in the query of clusterAllReplicas is the remote default one.
func TestMarkerOnEveryHost(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const path = "reports/migrations/20260104000000_marked.sql"
	f.fs[path] = file(f.env.SQL("CREATE TABLE IF NOT EXISTS m1@on (a UInt8) ENGINE = @replicated(m1) ORDER BY a;\n" +
		"ALTER TABLE m1@on ADD COLUMN IF NOT EXISTS b UInt8;\nINSERT INTO m1 (a) VALUES (1);\n" +
		"SELECT throwIf(1, 'marked boom');\nSELECT 2\n"))
	topology := engine.Topology{Settings: map[string]string{"log_queries": "1"}}
	logs := "system.query_log"
	if f.env.IsCluster() {
		topology.Cluster, topology.InsertQuorum = "{cluster}", 2
		logs = "clusterAllReplicas('" + f.env.Cluster + "', system.query_log)"
	}
	run := engine.NewRunID()
	if _, err := f.engine(t, engine.WithTopology(topology), engine.WithRunID(run)).Install(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "marked boom") {
		t.Fatalf("install: %v", err)
	}
	f.exec(t, "SYSTEM FLUSH LOGS"+f.env.OnCluster())
	rows, err := f.db.QueryContext(t.Context(), "SELECT JSONExtractUInt(log_comment, 'statement'), toString(type), "+
		"is_initial_query, hostName(), toString(query_kind) FROM "+logs+" WHERE event_date >= yesterday() "+
		"AND JSONExtractString(log_comment, 'database') = ? "+
		"AND JSONExtractString(log_comment, 'run') = ? AND JSONExtractString(log_comment, 'file') = ? "+
		"AND type != 'QueryStart'", dbName(t, f.db), run, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	hosts := map[string][]string{} // by statement and type
	var log []string
	for rows.Next() {
		var (
			n               uint64
			typ, host, kind string
			initial         uint8
		)
		if err := rows.Scan(&n, &typ, &initial, &host, &kind); err != nil {
			t.Fatal(err)
		}
		key := fmt.Sprintf("%d %s", n, typ)
		if !slices.Contains(hosts[key], host) {
			hosts[key] = append(hosts[key], host)
		}
		log = append(log, fmt.Sprintf("%s initial=%d %s %s", key, initial, host, kind))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(log)
	t.Logf("query_log:\n%s", strings.Join(log, "\n"))
	all, shards := 1, 1
	if f.env.IsCluster() {
		all, shards = f.env.Replicas(), f.env.Shards
	}
	for key, least := range map[string]int{
		"1 QueryFinish": all, "2 QueryFinish": shards, "3 QueryFinish": 1, "4 ExceptionWhileProcessing": 1,
	} {
		if len(hosts[key]) < least {
			t.Errorf("%s on %d host(s), want at least %d: %v", key, len(hosts[key]), least, hosts[key])
		}
	}
	for key := range hosts {
		if strings.HasPrefix(key, "5 ") {
			t.Errorf("statement 5, never sent, logged: %s", key)
		}
	}
	if !f.env.IsCluster() {
		return
	}
	var queued []string
	qrows, err := f.db.QueryContext(t.Context(), "SELECT value FROM system.zookeeper WHERE path = ? "+
		"AND position(value, ?) > 0 ORDER BY name", engine.DefaultDDLQueuePath,
		`"run":"`+run+`","file":"`+path+`"`)
	if err != nil {
		t.Fatal(err)
	}
	defer qrows.Close()
	for qrows.Next() {
		var v string
		if err := qrows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		_, after, _ := strings.Cut(v, `"statement":`)
		n, _, _ := strings.Cut(after, "}")
		queued = append(queued, n)
	}
	if err := qrows.Err(); err != nil {
		t.Fatal(err)
	}
	want(t, "statements in the DDL queue", queued, []string{"1", "2"})
}

// TestMigrationEvents: a migration without statements is recorded as executed; the
// event is written after the last statement; a failing statement leaves the ones
// before it applied, records a failed event naming the statement (Down: prefixed) and
// the run, and leaves the migration pending.
func TestMigrationEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const empty, slow, partial = 20260104000000, 20260104000100, 20260104000200
	f.fs["reports/migrations/20260104000000_empty.sql"] = file("-- nothing yet\n-- +goose Down\nSELECT 1\n")
	f.fs["reports/migrations/20260104000100_slow.sql"] = file("SELECT sleep(1);\nSELECT 1\n")
	install(t, f.engine(t))
	events := f.events(t)
	want(t, "events", events[len(events)-3:], []string{
		"reports/20260104000000 executed", "reports/20260104000100 executed", "core/0 bootstrap",
	})
	if _, ms := f.latest(t, slow, "executed"); ms < 1000 {
		t.Errorf("executed recorded %d ms after the start, before the last statement", ms)
	}

	const partialPath = "reports/migrations/20260104000200_partial.sql"
	f.fs[partialPath] = f.sql("CREATE TABLE IF NOT EXISTS p1%s (a UInt8) ENGINE = Memory;\n" +
		"SELECT throwIf(1, 'up boom');\nCREATE TABLE IF NOT EXISTS p2%[1]s (a UInt8) ENGINE = Memory\n")
	if _, err := f.engine(t, engine.WithRunID("0123456789ab")).Install(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "up boom") {
		t.Fatalf("install: %v", err)
	}
	tables := strings.Join(f.tables(t), " ")
	if !strings.Contains(tables, "p1") || strings.Contains(tables, "p2") {
		t.Fatalf("tables after the failure: %s", tables)
	}
	if msg, _ := f.latest(t, partial, "failed"); !strings.HasPrefix(msg, "statement 2 of 3 (line 2): ") ||
		!strings.Contains(msg, "up boom") {
		t.Errorf("failed event: %q", msg)
	}
	st, err := f.engine(t).Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if p := st.Modules[1].Pending; len(p) != 1 || p[0].Version != partial || p[0].Event.Action != "failed" ||
		p[0].Event.RunID != "0123456789ab" {
		t.Fatalf("pending: %+v", p[0].Event)
	}

	f.fs[partialPath] = f.sql("CREATE TABLE IF NOT EXISTS p1%s (a UInt8) ENGINE = Memory;\n" +
		"CREATE TABLE IF NOT EXISTS p2%[1]s (a UInt8) ENGINE = Memory\n-- +goose Down\n" +
		"DROP TABLE IF EXISTS p2%[1]s SYNC;\nSELECT throwIf(1, 'down boom');\nDROP TABLE IF EXISTS p1%[1]s SYNC\n")
	install(t, f.engine(t))
	if _, err := f.engine(t).Rollback(t.Context(), 0); err == nil || !strings.Contains(err.Error(), "down boom") {
		t.Fatalf("rollback: %v", err)
	}
	tables = strings.Join(f.tables(t), " ")
	if !strings.Contains(tables, "p1") || strings.Contains(tables, "p2") {
		t.Fatalf("tables after the failed rollback: %s", tables)
	}
	if msg, _ := f.latest(t, partial, "failed"); !strings.HasPrefix(msg, "down: statement 2 of 3 (line 5): ") ||
		!strings.Contains(msg, "down boom") {
		t.Errorf("failed event of Down: %q", msg)
	}
	// Pending again: the idempotent Up restores it (docs/spec/STATE_TABLES.md).
	if st, err = f.engine(t).Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p := st.Modules[1].Pending; len(p) != 1 || p[0].Version != partial || p[0].Event.Action != "failed" {
		t.Fatalf("pending after the failed rollback: %+v", p)
	}
}
