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
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// ErrNotTestEnvironment is returned where scratch databases are needed and the
// environment is not marked as a test environment.
var ErrNotTestEnvironment = errcode.New("config_invalid", "not a test environment: set test_environment: true "+
	"(only on disposable CI or local ClickHouse) to create scratch databases")

// DefaultCleanupTimeout bounds dropping a scratch database (docs/DESIGN.md, "Timeouts").
const DefaultCleanupTimeout = 2 * time.Minute

// Opener connects to a database of the same server.
type Opener func(ctx context.Context, database string) (*sql.DB, error)

// Env creates scratch databases.
type Env struct {
	// Cluster is the cluster for ON CLUSTER; empty in single-node topology.
	Cluster string
	// Replicated (with Cluster): the database of Admin has engine Replicated, and so
	// does a scratch database, with a Keeper path next to its own and the same shard and
	// replica arguments; its tables are dropped without ON CLUSTER (refused there).
	Replicated bool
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

// Prefix starts the name of every scratch database: modhouse_scratch_<UTC time of its
// creation, YYYYMMDDHHMMSS>_<random>.
const Prefix = "modhouse_scratch_"

// timeLayout is the time in the name of a scratch database.
const timeLayout = "20060102150405"

// LeftoverAge is the age from which a scratch database counts as left over by a run
// that was killed: older than any run (a run drops its databases on a failure and on a
// signal, bounded by DefaultCleanupTimeout).
const LeftoverAge = time.Hour

// Create creates an empty scratch database (Prefix) and connects to it.
func (e *Env) Create(ctx context.Context) (*Scratch, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	name := Prefix + time.Now().UTC().Format(timeLayout) + "_" + hex.EncodeToString(b[:])
	s := &Scratch{Name: name, env: e}
	engine := ""
	if e.Replicated {
		var err error
		if engine, err = e.replicatedEngine(ctx, name); err != nil {
			return nil, err
		}
	}
	if _, err := e.Admin.ExecContext(ctx, "CREATE DATABASE "+s.Name+e.onCluster()+engine); err != nil {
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

// replicatedEngine returns the ENGINE clause of the scratch database name: the engine
// Replicated of the database of Admin, with its Keeper path's last part replaced by
// name, and the same shard and replica arguments.
func (e *Env) replicatedEngine(ctx context.Context, name string) (string, error) {
	var full string
	if err := e.Admin.QueryRowContext(ctx, "SELECT engine_full FROM system.databases WHERE name = currentDatabase()").
		Scan(&full); err != nil {
		return "", fmt.Errorf("read the engine of the database: %w", err)
	}
	var args []string
	for _, t := range sqlfile.Lex(full) {
		if t.Kind == sqlfile.String {
			args = append(args, sqlfile.Unquote(t.Text))
		}
	}
	if !strings.HasPrefix(full, "Replicated(") || len(args) < 3 || !strings.Contains(args[0], "/") {
		return "", fmt.Errorf("%w: the database has engine %s, not Replicated with a Keeper path, shard and replica",
			errNotReplicated, full)
	}
	dir := args[0][:strings.LastIndex(args[0], "/")]

	return fmt.Sprintf(" ENGINE = Replicated(%s, %s, %s)", sqlfile.QuoteString(dir+"/"+name),
		sqlfile.QuoteString(args[1]), sqlfile.QuoteString(args[2])), nil
}

// errNotReplicated is returned when the topology is replicated and the database is not.
var errNotReplicated = errcode.New("config_invalid", "topology.mode is replicated")

// Leftovers returns the scratch databases of the server created more than LeftoverAge
// ago, by the time in their name (a name without one is of an older release): left over
// by a run that was killed. Nothing drops them, as another run could still use one.
func (e *Env) Leftovers(ctx context.Context) ([]string, error) {
	rows, err := e.Admin.QueryContext(ctx, "SELECT name FROM system.databases WHERE startsWith(name, ?) "+
		"ORDER BY name", Prefix)
	if err != nil {
		return nil, fmt.Errorf("read system.databases: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err //nolint:wrapcheck // a row of the query above
		}
		stamp, _, _ := strings.Cut(strings.TrimPrefix(name, Prefix), "_")
		created, err := time.Parse(timeLayout, stamp)
		if err != nil || time.Since(created) > LeftoverAge {
			out = append(out, name)
		}
	}

	return out, rows.Err() //nolint:wrapcheck // the query above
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
			q := "DROP TABLE IF EXISTS " + s.Name + "." + sqlfile.QuoteName(n)
			if !s.env.Replicated {
				q += s.env.onCluster()
			}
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
