// Package testenv creates scratch databases for schema refresh, consistency checks and
// test scenarios. They exist only where the project marks the environment as
// disposable (test_environment in modhouse.yaml).
package testenv

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// ErrNotTestEnvironment is returned by Create when the environment is not marked as a
// test environment.
var ErrNotTestEnvironment = errors.New("not a test environment: set test_environment: true " +
	"(only on disposable CI or local ClickHouse) to create scratch databases")

// DefaultCleanupTimeout bounds dropping a scratch database (docs/DESIGN.md, "Timeouts").
const DefaultCleanupTimeout = 2 * time.Minute

// Opener connects to a database of the same server.
type Opener func(ctx context.Context, database string) (*sql.DB, error)

// Env creates scratch databases.
type Env struct {
	// Allowed is test_environment of the project.
	Allowed bool
	// Cluster is the cluster for ON CLUSTER; empty in single-node topology.
	Cluster string
	// Admin executes CREATE / DROP DATABASE.
	Admin *sql.DB
	// Open connects to a scratch database.
	Open Opener
	// CleanupTimeout bounds DROP DATABASE; default DefaultCleanupTimeout.
	CleanupTimeout time.Duration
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
	if !e.Allowed {
		return nil, ErrNotTestEnvironment
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	s := &Scratch{Name: "modhouse_scratch_" + hex.EncodeToString(b[:]), env: e}
	if _, err := e.Admin.ExecContext(ctx, "CREATE DATABASE "+s.Name+e.onCluster()); err != nil {
		return nil, fmt.Errorf("create scratch database: %w", err)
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

func (s *Scratch) drop() error {
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(s.env.CleanupTimeout, DefaultCleanupTimeout))
	defer cancel()
	if _, err := s.env.Admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+s.Name+s.env.onCluster()+" SYNC"); err != nil {
		return fmt.Errorf("drop scratch database %s: %w", s.Name, err)
	}

	return nil
}

func (e *Env) onCluster() string {
	if e.Cluster == "" {
		return ""
	}

	return " ON CLUSTER '" + e.Cluster + "'"
}
