// Package testenv creates scratch databases for schema refresh, consistency checks and
// modhouse check. They exist only where the project marks the environment as disposable
// (test_environment in modhouse.yaml): the caller checks it (config.ScratchDatabases).
package testenv

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// ErrNotTestEnvironment is returned where scratch databases are needed and the
// environment is not marked as a test environment.
var ErrNotTestEnvironment = errors.New("not a test environment: set test_environment: true " +
	"(only on disposable CI or local ClickHouse) to create scratch databases")

// DefaultCleanupTimeout bounds dropping a scratch database (docs/DESIGN.md, "Timeouts").
const DefaultCleanupTimeout = 2 * time.Minute

// Opener connects to a database of the same server.
type Opener func(ctx context.Context, database string) (*sql.DB, error)

// Env creates scratch databases.
type Env struct {
	// Cluster is the cluster for ON CLUSTER; empty in single-node topology.
	Cluster string
	// Admin executes CREATE / DROP DATABASE.
	Admin *sql.DB
	// Open connects to a scratch database.
	Open Opener
	// CleanupTimeout bounds DROP DATABASE; default DefaultCleanupTimeout.
	CleanupTimeout time.Duration
	// Logger, when set, logs the name of every database created.
	Logger *slog.Logger
}

// Scratch is an empty database that Close drops.
type Scratch struct {
	Name string
	DB   *sql.DB
	env  *Env
}

// Create creates an empty scratch database named modhouse_scratch_<random> and connects
// to it.
func (e *Env) Create(ctx context.Context) (*Scratch, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	s := &Scratch{Name: "modhouse_scratch_" + hex.EncodeToString(b[:]), env: e}
	if _, err := e.Admin.ExecContext(ctx, "CREATE DATABASE "+s.Name+e.onCluster()); err != nil {
		return nil, fmt.Errorf("create scratch database: %w", err)
	}
	if e.Logger != nil {
		e.Logger.InfoContext(ctx, "scratch database", "name", s.Name)
	}
	db, err := e.Open(ctx, s.Name)
	if err != nil {
		return nil, errors.Join(err, s.drop()) //nolint:contextcheck // see Close
	}
	s.DB = db

	return s, nil
}

// Close closes the connection and drops the database, even when ctx of Create was
// canceled.
func (s *Scratch) Close() error {
	var err error
	if s.DB != nil {
		err = s.DB.Close()
	}

	return errors.Join(err, s.drop())
}

// dropParallel is the number of tables dropped at the same time.
const dropParallel = 16

// drop drops the tables of the database at the same time, then the database. Dropping
// a table may wait on the server without using it: a Kafka table waits up to 3 s for
// its consumer to close (always, when no broker is reachable), and DROP DATABASE shuts
// its tables down one by one. In cluster topology the statements of different tables
// run in parallel when the server has distributed_ddl.pool_size > 1. Dependencies are
// not checked (everything goes). No SYNC: nothing reuses the random name.
func (s *Scratch) drop() error {
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(s.env.CleanupTimeout, DefaultCleanupTimeout))
	defer cancel()
	s.dropTables(ctx)
	if _, err := s.env.Admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+s.Name+s.env.onCluster()); err != nil {
		return fmt.Errorf("drop scratch database %s: %w", s.Name, err)
	}

	return nil
}

// dropTables drops the tables best effort: what remains goes with the database.
func (s *Scratch) dropTables(ctx context.Context) {
	names, err := s.tables(ctx)
	if err != nil {
		return
	}
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"check_table_dependencies": 0}))
	sem := make(chan struct{}, dropParallel)
	var wg sync.WaitGroup
	for _, n := range names {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			q := "DROP TABLE IF EXISTS " + s.Name + "." + sqlfile.QuoteName(n) + s.env.onCluster()
			_, _ = s.env.Admin.ExecContext(ctx, q)
		})
	}
	wg.Wait()
}

// tables lists the tables of the database.
func (s *Scratch) tables(ctx context.Context) ([]string, error) {
	rows, err := s.env.Admin.QueryContext(ctx, "SELECT name FROM system.tables WHERE database = ? AND NOT is_temporary",
		s.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		names = append(names, n)
	}

	return names, rows.Err()
}

func (e *Env) onCluster() string {
	if e.Cluster == "" {
		return ""
	}

	return " ON CLUSTER '" + e.Cluster + "'"
}
