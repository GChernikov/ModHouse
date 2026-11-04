package state

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// DDLTask is an unfinished entry of system.distributed_ddl_queue on one host.
type DDLTask struct {
	Entry  string
	Host   string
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
	fmt.Fprintf(&b, "%d unfinished distributed DDL task(s) of the database:", len(e.Tasks))
	for _, t := range e.Tasks {
		fmt.Fprintf(&b, "\n  %s on %s (%s): %s", t.Entry, t.Host, t.Status, t.Query)
	}

	return b.String()
}

// UnfinishedDDL lists entries of system.distributed_ddl_queue of the cluster that are
// not finished on some host and refer to the connection database. The query text in
// the queue has table names qualified with the database by the initiator, so the
// filter is " <db>." or " `<db>`." in the query. Empty in single topology.
func (s *Store) UnfinishedDDL(ctx context.Context) ([]DDLTask, error) {
	if !s.cluster() {
		return nil, nil
	}
	cluster, err := s.clusterName(ctx)
	if err != nil {
		return nil, err
	}
	q := `SELECT entry, ifNull(host, ''), toString(status), query
FROM system.distributed_ddl_queue
WHERE cluster = ? AND status IN ('Inactive', 'Active')
  AND (position(query, concat(' ', currentDatabase(), '.')) > 0
       OR position(query, concat(' ` + "`" + `', currentDatabase(), '` + "`" + `.')) > 0)
ORDER BY entry, host`
	var out []DDLTask
	err = retryKeeper(ctx, func() error {
		out, err = s.readDDLQueue(ctx, q, cluster)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read system.distributed_ddl_queue: %w", err)
	}

	return out, nil
}

func (s *Store) readDDLQueue(ctx context.Context, q, cluster string) ([]DDLTask, error) {
	rows, err := s.db.QueryContext(ctx, q, cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DDLTask
	for rows.Next() {
		var t DDLTask
		if err := rows.Scan(&t.Entry, &t.Host, &t.Status, &t.Query); err != nil {
			return nil, err
		}
		out = append(out, t)
	}

	return out, rows.Err()
}

// codeKeeperException is ClickHouse's KEEPER_EXCEPTION.
const codeKeeperException = 999

// keeperRetries bounds the attempts of retryKeeper; keeperBackoff is the pause before
// the second attempt and grows linearly.
var (
	keeperRetries = 5
	keeperBackoff = 200 * time.Millisecond
)

// retryKeeper runs fn again after a Keeper error. Reading system.distributed_ddl_queue
// lists the task nodes and then reads each one; ClickHouse removes old tasks meanwhile
// (more than distributed_ddl.max_tasks_in_queue, default 1000), and the read fails with
// "No node". The next read does not see the removed task.
func retryKeeper(ctx context.Context, fn func() error) error {
	var err error
	for i := range keeperRetries {
		if err = fn(); err == nil || !isKeeperError(err) || i == keeperRetries-1 {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Duration(i+1) * keeperBackoff):
		}
	}

	return err
}

func isKeeperError(err error) bool {
	var ex *clickhouse.Exception

	return errors.As(err, &ex) && ex.Code == codeKeeperException
}

// clusterName expands a "{macro}" cluster name with getMacro.
func (s *Store) clusterName(ctx context.Context) (string, error) {
	name := s.cfg.Cluster
	if !strings.HasPrefix(name, "{") || !strings.HasSuffix(name, "}") {
		return name, nil
	}
	var out string
	if err := s.db.QueryRowContext(ctx, "SELECT getMacro(?)", name[1:len(name)-1]).Scan(&out); err != nil {
		return "", fmt.Errorf("expand cluster name %s: %w", name, err)
	}

	return out, nil
}

// AwaitDDL waits up to timeout until UnfinishedDDL is empty (STATE_TABLES.md, "Unknown
// outcome"); otherwise it returns a *PendingDDLError.
func (s *Store) AwaitDDL(ctx context.Context, timeout, poll time.Duration, log *slog.Logger) error {
	if poll <= 0 {
		poll = time.Second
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
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(min(poll, max(time.Until(deadline), 0))):
		}
	}
}
