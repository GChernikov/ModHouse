package state

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// DDLTask is an unfinished task of the distributed DDL queue on one host.
type DDLTask struct {
	Entry string
	Host  string
	// Status is Active (the host runs it) or Inactive (the host has not taken it).
	Status string
	Query  string
}

// PendingDDLError is returned when distributed DDL of the database is still running
// after the wait.
type PendingDDLError struct {
	Tasks []DDLTask
}

func (e *PendingDDLError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d unfinished DDL task(s) of the database:", len(e.Tasks))
	for _, t := range e.Tasks {
		fmt.Fprintf(&b, "\n  %s on %s (%s): %s", t.Entry, t.Host, t.Status, t.Query)
	}

	return b.String()
}

// Code is the code of the error (errcode).
func (*PendingDDLError) Code() string { return "ddl_pending" }

// DefaultDDLQueue is distributed_ddl.path of a server that does not set it.
const DefaultDDLQueue = "/clickhouse/task_queue/ddl"

// ErrDDLQueue is returned when the distributed DDL queue is not at Config.DDLQueue.
var ErrDDLQueue = errcode.New("server_setup", "the distributed DDL queue is not in Keeper at this path; "+
	"set topology.ddl_queue_path to distributed_ddl.path of the server")

// UnfinishedDDL lists the tasks of the distributed DDL queue that some host has not
// finished and that modhouse sent for the connection database: the log_comment of the
// settings of the entry is a Marker of the database. Empty in single topology.
//
// The queue is read from Keeper through system.zookeeper, not system.distributed_ddl_queue:
// up to 25.x that table reads every node of the queue in one transaction and fails with
// "No node" while ClickHouse removes old tasks (more than distributed_ddl.max_tasks_in_queue),
// which on a busy cluster is minutes at a time; system.zookeeper skips a vanished node.
// The entries of other tools and databases are not read past their text.
//
// In a Replicated database (Config.Replicated) they are the active replicas behind the
// log of the database instead (Laggards).
func (s *Store) UnfinishedDDL(ctx context.Context) ([]DDLTask, error) {
	if !s.cluster() {
		return nil, nil
	}
	if s.cfg.Replicated {
		lagging, _, err := s.Laggards(ctx)

		return lagging, err
	}
	var (
		out []DDLTask
		err error
	)
	err = retryKeeper(ctx, func() error {
		out, err = s.readDDLQueue(ctx)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read the distributed DDL queue %s: %w", s.queue(), err)
	}

	return out, nil
}

func (s *Store) queue() string { return cmp.Or(s.cfg.DDLQueue, DefaultDDLQueue) }

func (s *Store) readDDLQueue(ctx context.Context) ([]DDLTask, error) {
	queue := s.queue()
	var n uint64
	if err := s.db.QueryRowContext(ctx, "SELECT count() FROM system.zookeeper WHERE path = ? AND name = ?",
		path.Dir(queue), path.Base(queue)).Scan(&n); err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, ErrDDLQueue
	}
	entries, err := s.ownEntries(ctx, queue)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	// system.zookeeper reads only the paths of a condition path = or path IN with
	// constants, so the paths are written into the query, quoted.
	paths := make([]string, 0, 2*len(entries))
	for _, e := range entries {
		paths = append(paths, sqlfile.QuoteString(queue+"/"+e.name+"/finished"),
			sqlfile.QuoteString(queue+"/"+e.name+"/active"))
	}
	rows, err := s.db.QueryContext(ctx, "SELECT path, name FROM system.zookeeper WHERE path IN ("+
		strings.Join(paths, ", ")+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	done := make(map[string]bool)
	for rows.Next() {
		var p, host string
		if err := rows.Scan(&p, &host); err != nil {
			return nil, err
		}
		done[p+"/"+host] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []DDLTask
	for _, e := range entries {
		for _, h := range e.hosts {
			if done[queue+"/"+e.name+"/finished/"+h] {
				continue
			}
			status := "Inactive"
			if done[queue+"/"+e.name+"/active/"+h] {
				status = "Active"
			}
			out = append(out, DDLTask{Entry: e.name, Host: h, Status: status, Query: e.query})
		}
	}

	return out, nil
}

// ddlEntry is a task of the distributed DDL queue: the node and the parts of its text
// (DDLLogEntry: "key: value" lines) modhouse reads.
type ddlEntry struct {
	name, query string
	hosts       []string
}

// ownEntries returns the entries of the queue marked for the connection database, by
// name.
func (s *Store) ownEntries(ctx context.Context, queue string) ([]ddlEntry, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name, value FROM system.zookeeper WHERE path = ? "+
		"AND position(value, ?) > 0 ORDER BY name", queue, markerPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ddlEntry
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		if e, ok := parseDDLEntry(value, s.cfg.Database); ok {
			e.name = name
			out = append(out, e)
		}
	}

	return out, rows.Err()
}

// quotedRe matches a literal quoted with ' and backslash escapes.
var quotedRe = regexp.MustCompile(`'(?:[^'\\]|\\.)*'`)

// parseDDLEntry reads the query, the hosts and the log_comment of the text of a queue
// entry; ok when the log_comment is a Marker of database.
func parseDDLEntry(text, database string) (ddlEntry, bool) {
	var (
		e      ddlEntry
		marked bool
	)
	for line := range strings.SplitSeq(text, "\n") {
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "query":
			e.query = sqlfile.Unquote("'" + value + "'")
		case "hosts":
			for _, h := range quotedRe.FindAllString(value, -1) {
				e.hosts = append(e.hosts, sqlfile.Unquote(h))
			}
		case "settings":
			_, comment, ok := strings.Cut(value, CommentSetting+" = ")
			if lit := quotedRe.FindString(comment); ok && strings.HasPrefix(comment, lit) && lit != "" {
				var m marker
				marked = json.Unmarshal([]byte(sqlfile.Unquote(lit)), &m) == nil && m.Tool == markerTool &&
					m.Database == database
			}
		}
	}

	return e, marked
}

// keeperBudget bounds the time retryKeeper retries for; keeperBackoff is the pause
// before the second attempt, growing linearly up to keeperMaxBackoff.
var (
	keeperBudget     = time.Minute
	keeperBackoff    = 200 * time.Millisecond
	keeperMaxBackoff = 2 * time.Second
)

// retryKeeper runs fn again after a Keeper error (a connection lost, a session expired),
// for up to keeperBudget.
func retryKeeper(ctx context.Context, fn func() error) error {
	start := time.Now()
	for i := 1; ; i++ {
		err := fn()
		if err == nil || !isKeeperError(err) {
			return err
		}
		pause := min(time.Duration(i)*keeperBackoff, keeperMaxBackoff)
		if time.Since(start)+pause > keeperBudget {
			return err
		}
		if err := sleep(ctx, pause); err != nil {
			return err
		}
	}
}

// sleep waits for d; it returns the cause of ctx when ctx is done first.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

func isKeeperError(err error) bool { return chsql.Is(err, chsql.KeeperException) }

// Laggards reads the replicas of the Replicated database of the connection from the
// cluster ClickHouse names after it in system.clusters: the active ones behind the log
// of the database (a DDLTask each, the lag in Query), and the inactive ones by host. An
// inactive replica applies the log in its order when it is back, so a run does not
// wait for it (docs/research/SERVER_FACTS.md, "A Replicated database on two shards").
func (s *Store) Laggards(ctx context.Context) ([]DDLTask, []string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT host_name, toUInt8(ifNull(is_active, 0)),
    toUInt64(ifNull(replication_lag, 0))
FROM system.clusters WHERE cluster = currentDatabase() ORDER BY host_name`)
	if err != nil {
		return nil, nil, fmt.Errorf("read the replicas of the database: %w", err)
	}
	defer rows.Close()
	var (
		lagging  []DDLTask
		inactive []string
	)
	for rows.Next() {
		var (
			host   string
			active uint8
			lag    uint64
		)
		if err := rows.Scan(&host, &active, &lag); err != nil {
			return nil, nil, fmt.Errorf("read the replicas of the database: %w", err)
		}
		switch {
		case active == 0:
			inactive = append(inactive, host)
		case lag > 0:
			lagging = append(lagging, DDLTask{
				Entry: "the log of the database", Host: host, Status: "Active",
				Query: fmt.Sprintf("%d entries behind", lag),
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the replicas of the database: %w", err)
	}

	return lagging, inactive, nil
}

// AwaitDDL waits up to timeout until UnfinishedDDL is empty (STATE_TABLES.md, "Unknown
// outcome"); otherwise it returns a *PendingDDLError. In a Replicated database the
// inactive replicas are logged as a warning, not waited for.
func (s *Store) AwaitDDL(ctx context.Context, timeout, poll time.Duration, log *slog.Logger) error {
	if poll <= 0 {
		poll = time.Second
	}
	if s.cluster() && s.cfg.Replicated && log != nil {
		if _, inactive, err := s.Laggards(ctx); err == nil && len(inactive) > 0 {
			errcode.Warning(ctx, log, "replica_inactive", "inactive replicas of the Replicated database: not "+
				"waited for, they apply its log when back", "replicas", strings.Join(inactive, ", "))
		}
	}
	deadline := time.Now().Add(timeout)
	for logged := false; ; logged = true {
		tasks, err := s.UnfinishedDDL(ctx)
		if err != nil || len(tasks) == 0 {
			return err
		}
		if !time.Now().Before(deadline) {
			return &PendingDDLError{Tasks: tasks}
		}
		if !logged && log != nil {
			log.InfoContext(ctx, "waiting for unfinished distributed DDL", "tasks", len(tasks), "timeout", timeout)
		}
		if err := sleep(ctx, min(poll, max(time.Until(deadline), 0))); err != nil {
			return err
		}
	}
}
