//go:build integration

package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// guideQueries returns the SQL blocks of the section "If a deployment fails" of the playbook
// by the word of their first line (-- journal: …).
func guideQueries(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("../../docs/guides/MIGRATION_PLAYBOOK.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "\n## If a deployment fails\n")
	if !ok {
		t.Fatal("no section If a deployment fails")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	out := map[string]string{}
	for _, m := range regexp.MustCompile("(?s)```sql\n-- (\\w+):[^\n]*\n(.*?)```").FindAllStringSubmatch(section, -1) {
		out[m[1]] = m[2]
	}
	for _, name := range []string{"journal", "queue", "logs", "mutations"} {
		if out[name] == "" {
			t.Fatalf("no query %s in the guide", name)
		}
	}

	return out
}

// rows runs q with the parameters of the guide and returns its rows, each as its
// columns joined by " | ".
func rows(t *testing.T, db *sql.DB, q string, params clickhouse.Parameters) []string {
	t.Helper()
	out, err := query(t, db, q, params)
	if err != nil {
		t.Fatalf("%v\n%s", err, q)
	}

	return out
}

// errNoNode: system.distributed_ddl_queue failed with "No node" every time it was read.
var errNoNode = errors.New("the queue failed with No node every time")

// query is rows that returns errNoNode instead of failing. It runs q again after "No
// node", as the guide says: up to 25.x system.distributed_ddl_queue fails so while the
// server removes old tasks, for minutes on a busy queue (SERVER_FACTS.md, addendum of
// 2026-11-11).
func query(t *testing.T, db *sql.DB, q string, params clickhouse.Parameters) ([]string, error) {
	t.Helper()
	ctx := clickhouse.Context(t.Context(), clickhouse.WithParameters(params))
	var (
		r   *sql.Rows
		err error
	)
	for range 30 {
		if r, err = db.QueryContext(ctx, q); err == nil || !strings.Contains(err.Error(), "No node") {
			break
		}
		time.Sleep(time.Second)
	}
	switch {
	case err != nil && strings.Contains(err.Error(), "No node"):
		return nil, fmt.Errorf("%w: %w", errNoNode, err)
	case err != nil:
		return nil, err
	}
	defer r.Close()
	cols, err := r.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for r.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := r.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprint(deref(v))
		}
		out = append(out, strings.Join(parts, " | "))
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}

	return out, nil
}

// deref prints a pointer of a Nullable column as its value, or NULL.
func deref(v any) any {
	switch p := v.(type) {
	case *string:
		if p == nil {
			return "NULL"
		}

		return *p
	case *uint16:
		if p == nil {
			return "NULL"
		}

		return *p
	}

	return v
}

// TestDeployFailureGuide: the queries of the playbook ("If a deployment fails"), given the
// run of a failed install, find its failed event, every statement on the hosts that ran
// it (the queue per host, on a cluster), the failed statement and its unfinished
// mutation; a statement never sent has no row. It is the test of the facts of the
// marker in SERVER_FACTS.md (addendum of M2).
func TestDeployFailureGuide(t *testing.T) {
	t.Parallel()
	queries := guideQueries(t)
	f := newFixture(t)
	const path = "reports/migrations/20260104000000_guide.sql"
	f.fs[path] = file(f.env.SQL("CREATE TABLE IF NOT EXISTS g1@on (id UInt64, s String, n UInt64) " +
		"ENGINE = @replicated(g1) ORDER BY id;\nINSERT INTO g1 (id, s) VALUES (1, 'x');\n" +
		"ALTER TABLE g1@on UPDATE n = toUInt64(s) WHERE n = 0;\nSELECT throwIf(1, 'guide boom');\nSELECT 2\n"))
	topology := engine.Topology{Settings: map[string]string{"log_queries": "1"}}
	cluster := "default"
	if f.env.IsCluster() {
		topology.Cluster, topology.InsertQuorum = "{cluster}", 2
		cluster = f.env.Cluster
	}
	run := engine.NewRunID()
	if _, err := f.engine(t, engine.WithTopology(topology), engine.WithRunID(run)).Install(t.Context()); err == nil ||
		!strings.Contains(err.Error(), "guide boom") {
		t.Fatalf("install: %v", err)
	}
	t.Cleanup(func() { // the mutation retries forever
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
		defer cancel()
		_, _ = f.db.ExecContext(ctx, "KILL MUTATION"+f.env.OnCluster()+" WHERE database = currentDatabase() SYNC")
	})
	f.exec(t, "SYSTEM FLUSH LOGS"+f.env.OnCluster())
	params := clickhouse.Parameters{"run": run, "database": dbName(t, f.db), "cluster": cluster}

	// The first install of the fixture is this run too: the failed event comes last.
	journal := rows(t, f.db, queries["journal"], params)
	if len(journal) == 0 ||
		!strings.Contains(journal[len(journal)-1], "| failed | 20260104000000_guide.sql | statement 4 of 5") {
		t.Errorf("journal: %q", journal)
	}

	// The marker reaches the query each host runs from the queue; the ALTER of a
	// replicated table is run by one replica of each shard (SERVER_FACTS.md, addendum of
	// M2).
	all, shards := 1, 1
	if f.env.IsCluster() {
		all, shards = f.env.Replicas(), f.env.Shards
	}
	logs := rows(t, f.db, queries["logs"], params)
	hosts := map[string]map[string]bool{} // by statement and type
	for _, r := range logs {
		c := strings.Split(r, " | ") // file, section, statement, host, initial, kind, type, code
		if c[0] != path {
			continue
		}
		key := c[2] + " " + c[6]
		if hosts[key] == nil {
			hosts[key] = map[string]bool{}
		}
		hosts[key][c[3]] = true
	}
	for key, least := range map[string]int{
		"1 QueryFinish": all, "2 QueryFinish": 1, "3 QueryFinish": shards, "4 ExceptionWhileProcessing": 1,
	} {
		if len(hosts[key]) < least {
			t.Errorf("logs: %s on %d host(s), want at least %d:\n%s", key, len(hosts[key]), least,
				strings.Join(logs, "\n"))
		}
	}
	for key := range hosts {
		if strings.HasPrefix(key, "5 ") {
			t.Errorf("logs: statement 5, never sent, has a row:\n%s", strings.Join(logs, "\n"))
		}
	}

	if f.env.IsCluster() { // a single server has no queue
		queue, err := query(t, f.db, queries["queue"], params)
		switch {
		case errors.Is(err, errNoNode) && strings.HasPrefix(chtest.Scalar[string](t, f.db, "SELECT version()"), "25."):
			t.Logf("the queue is not checked, the server removes old tasks: %v", err)
		case err != nil:
			t.Fatalf("%v\n%s", err, queries["queue"])
		}
		finished := 0
		for _, r := range queue {
			if strings.HasPrefix(r, path+" | 1 | ") && strings.Contains(r, " | Finished | 0 | ") {
				finished++
			}
		}
		if err == nil && finished != f.env.Replicas() {
			t.Errorf("queue: statement 1 finished on %d host(s), want %d:\n%s", finished, f.env.Replicas(),
				strings.Join(queue, "\n"))
		}
	}

	// The mutation of statement 3 fails in the background, after its QueryFinish.
	deadline := time.Now().Add(time.Minute)
	for {
		mutations := strings.Join(rows(t, f.db, queries["mutations"], params), "\n")
		if strings.Contains(mutations, "| g1 | ") && strings.Contains(mutations, "Cannot parse") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mutations: no failing mutation of g1:\n%s", mutations)
		}
		time.Sleep(time.Second)
	}
}
