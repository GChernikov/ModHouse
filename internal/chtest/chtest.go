// Package chtest provides helpers for integration tests against a real ClickHouse
// started by `make up-single` or `make up-cluster`.
//
// Environment:
//
//	MODHOUSE_TEST_DSN       clickhouse://user:password@host:port/database
//	MODHOUSE_TEST_TOPOLOGY  single (default) | cluster
//	MODHOUSE_TEST_CLUSTER   cluster name for cluster topology (default "modhouse")
//	MODHOUSE_TEST_HTTP_URL  HTTP interface of the same server, e.g. http://localhost:18123
//	                       (optional; tests that need it are skipped without it)
//	MODHOUSE_TEST_SHARDS    shards of the cluster, of two replicas each (default 1)
//	MODHOUSE_TEST_SERVER_CONFIG  the server configuration of docker/ (odd, eager); empty
//	                       for the defaults
package chtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	// Registers the "clickhouse" database/sql driver.
	_ "github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/testenv"
)

// Env describes the ClickHouse under test.
type Env struct {
	DSN      string
	Topology string
	Cluster  string
	HTTPURL  string
	// Shards of the cluster (two replicas each): 2 on docker/shards.
	Shards int
	// ReplicaDSNs are the DSNs of every replica of the cluster (MODHOUSE_TEST_REPLICA_DSNS),
	// the first one DSN's server; empty when not given.
	ReplicaDSNs []string
	// ServerConfig is the server configuration of docker/ (MODHOUSE_TEST_SERVER_CONFIG:
	// odd, eager); empty for the defaults.
	ServerConfig string
}

// Replicas is the number of servers of the cluster (1 on a single server).
func (e Env) Replicas() int {
	if !e.IsCluster() && !e.IsReplicated() {
		return 1
	}

	return 2 * e.Shards
}

// IsCluster reports whether the tests run against a cluster with ON CLUSTER (the
// cluster topology).
func (e Env) IsCluster() bool { return e.Topology == "cluster" }

// IsReplicated reports whether the tests run against databases with engine Replicated
// on a cluster (the replicated topology): no ON CLUSTER inside them.
func (e Env) IsReplicated() bool { return e.Topology == "replicated" }

// ReplicaDSN returns the DSN of database on replica i of ReplicaDSNs (0 is the server
// of DSN); the test is skipped when there is no such replica.
func (e Env) ReplicaDSN(tb testing.TB, i int, database string) string {
	tb.Helper()
	if i >= len(e.ReplicaDSNs) {
		tb.Skipf("replica %d: MODHOUSE_TEST_REPLICA_DSNS has %d", i, len(e.ReplicaDSNs))
	}
	dsn, err := dsnOf(e.ReplicaDSNs[i], database)
	if err != nil {
		tb.Fatal(err)
	}

	return dsn
}

// OnCluster is " ON CLUSTER '{cluster}'" in cluster topology, "" otherwise.
func (e Env) OnCluster() string {
	if e.IsCluster() {
		return " ON CLUSTER '{cluster}'"
	}

	return ""
}

// replicated matches @replicated(NAME) in test SQL.
var replicated = regexp.MustCompile(`@replicated\((\w+)\)`)

// SQL fills the placeholders of test SQL for the topology under test: @on is
// OnCluster, @cluster the cluster of a Distributed table ({cluster}, or default on a
// single server), @replicated(NAME) a ReplicatedMergeTree with a path of NAME in the
// shard (MergeTree on a single server, without arguments in a Replicated database).
func (e Env) SQL(s string) string {
	cluster, engine := "default", "MergeTree"
	switch {
	case e.IsCluster():
		cluster = "{cluster}"
		engine = "ReplicatedMergeTree('/clickhouse/{cluster}/{shard}/{database}/$1-{uuid}', '{replica}')"
	case e.IsReplicated():
		cluster, engine = "{cluster}", "ReplicatedMergeTree"
	}
	s = replicated.ReplaceAllString(s, engine)

	return strings.NewReplacer("@on", e.OnCluster(), "@cluster", cluster).Replace(s)
}

// Files reads the files under dir (e.g. a module in testdata) by slash path relative to
// dir, with the placeholders of SQL filled (SQL).
func (e Env) Files(tb testing.TB, dir string) map[string]string {
	tb.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p) //nolint:gosec // test data
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = e.SQL(string(data))

		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}

	return out
}

// WriteFiles writes files (slash path relative to dir → content) under dir.
func WriteFiles(tb testing.TB, dir string, files map[string]string) {
	tb.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil { //nolint:gosec // test files
			tb.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			tb.Fatal(err)
		}
	}
}

// LoadEnv reads the environment; the test is skipped when MODHOUSE_TEST_DSN is not set.
func LoadEnv(tb testing.TB) Env {
	tb.Helper()

	dsn := os.Getenv("MODHOUSE_TEST_DSN")
	if dsn == "" {
		tb.Skip("MODHOUSE_TEST_DSN is not set; start ClickHouse with `make up-single` or `make up-cluster`")
	}

	env := Env{
		DSN: dsn, Topology: os.Getenv("MODHOUSE_TEST_TOPOLOGY"), Cluster: os.Getenv("MODHOUSE_TEST_CLUSTER"),
		HTTPURL:      os.Getenv("MODHOUSE_TEST_HTTP_URL"),
		ReplicaDSNs:  strings.Fields(os.Getenv("MODHOUSE_TEST_REPLICA_DSNS")),
		ServerConfig: os.Getenv("MODHOUSE_TEST_SERVER_CONFIG"),
	}
	if env.Topology == "" {
		env.Topology = "single"
	}
	if env.Cluster == "" {
		env.Cluster = "modhouse"
	}
	if n, err := strconv.Atoi(os.Getenv("MODHOUSE_TEST_SHARDS")); err == nil && n > 0 {
		env.Shards = n
	} else {
		env.Shards = 1
	}

	return env
}

// Open connects to the database under test and closes the connection when the test ends.
func Open(tb testing.TB, env Env) *sql.DB {
	tb.Helper()
	return OpenContext(tb.Context(), tb, env)
}

func OpenContext(ctx context.Context, tb testing.TB, env Env) *sql.DB {
	tb.Helper()

	db, err := sql.Open("clickhouse", env.DSN)
	if err != nil {
		tb.Fatalf("open %s: %v", env.DSN, err)
	}
	tb.Cleanup(func() { _ = db.Close() })

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		tb.Fatalf("ping ClickHouse: %v", err)
	}

	return db
}

// Database creates an empty database (ON CLUSTER in cluster topology), returns a
// connection to it and drops it when the test ends.
func Database(tb testing.TB, env Env) *sql.DB {
	tb.Helper()
	return DatabaseContext(tb.Context(), tb, env)
}

func DatabaseContext(ctx context.Context, tb testing.TB, env Env) *sql.DB {
	tb.Helper()
	_, db := NewDatabaseContext(ctx, tb, env)

	return db
}

// NewDatabase is Database that also returns the environment of the new database (its
// DSN).
func NewDatabase(tb testing.TB, env Env) (Env, *sql.DB) {
	tb.Helper()
	return NewDatabaseContext(tb.Context(), tb, env)
}

func NewDatabaseContext(ctx context.Context, tb testing.TB, env Env) (Env, *sql.DB) {
	tb.Helper()

	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		tb.Fatal(err)
	}

	return NamedDatabaseContext(ctx, tb, env, "test_"+hex.EncodeToString(b[:]))
}

// NamedDatabase is NewDatabase with a given name, dropped first if it exists: a name
// only one test uses.
func NamedDatabase(tb testing.TB, env Env, name string) (Env, *sql.DB) {
	tb.Helper()
	return NamedDatabaseContext(tb.Context(), tb, env, name)
}

func NamedDatabaseContext(ctx context.Context, tb testing.TB, env Env, name string) (Env, *sql.DB) {
	tb.Helper()

	dbEnv, drop, err := CreateDatabase(ctx, OpenContext(ctx, tb, env), env, name)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := drop(); err != nil {
			tb.Log(err)
		}
	})

	return dbEnv, OpenContext(ctx, tb, dbEnv)
}

// CreateDatabase creates the database name with admin (ON CLUSTER in cluster topology;
// with engine Replicated on every replica in replicated topology), dropped first if it
// exists, and returns its environment and the function that drops it: for a caller
// without a testing.TB (the commands of a test script).
func CreateDatabase(ctx context.Context, admin *sql.DB, env Env, name string) (Env, func() error, error) {
	onCluster, engine := "", ""
	if env.IsCluster() || env.IsReplicated() {
		onCluster = " ON CLUSTER '" + env.Cluster + "'"
	}
	if env.IsReplicated() {
		engine = " ENGINE = Replicated(" + sqlfile.QuoteString("/clickhouse/databases/"+name) +
			", '{shard}', '{replica}')"
	}
	quoted := sqlfile.QuoteName(name)
	drop := "DROP DATABASE IF EXISTS " + quoted + onCluster + " SYNC"
	if _, err := admin.ExecContext(ctx, drop); err != nil {
		return env, nil, fmt.Errorf("drop database %s: %w", name, err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+quoted+onCluster+engine); err != nil {
		return env, nil, fmt.Errorf("create database %s: %w", name, err)
	}
	dbEnv := env
	var err error
	if dbEnv.DSN, err = dsnOf(env.DSN, name); err != nil {
		return env, nil, fmt.Errorf("parse DSN: %w", err)
	}

	return dbEnv, func() error {
		if _, err := admin.ExecContext(context.WithoutCancel(ctx), drop); err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}

		return nil
	}, nil
}

// dsnOf returns dsn with the database replaced.
func dsnOf(dsn, database string) (string, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", err
	}
	u.Path = "/" + database

	return u.String(), nil
}

// Database returns the database of the DSN.
func (e Env) Database() string {
	u, err := url.Parse(e.DSN)
	if err != nil {
		return ""
	}

	return strings.TrimPrefix(u.Path, "/")
}

// Scratch returns a factory of scratch databases on the server under test
// (engine.NewDatabase), made as config.ScratchDatabases makes them (testenv).
func Scratch(tb testing.TB, env Env) func(context.Context) (*sql.DB, func() error, error) {
	tb.Helper()
	e := &testenv.Env{Admin: Open(tb, env), Open: Opener(env), Replicated: env.IsReplicated()}
	if env.IsCluster() || env.IsReplicated() {
		e.Cluster = env.Cluster
	}

	return func(ctx context.Context) (*sql.DB, func() error, error) {
		s, err := e.Create(ctx)
		if err != nil {
			return nil, nil, err
		}

		return s.DB, s.Close, nil
	}
}

// Opener returns a function that connects to a database of the server under test.
func Opener(env Env) func(ctx context.Context, database string) (*sql.DB, error) {
	return func(ctx context.Context, database string) (*sql.DB, error) {
		dsn, err := dsnOf(env.DSN, database)
		if err != nil {
			return nil, err
		}
		db, err := sql.Open("clickhouse", dsn)
		if err != nil {
			return nil, err
		}
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()

			return nil, err
		}

		return db, nil
	}
}

// EagerDictionaries reports whether the server loads dictionaries at CREATE
// (dictionaries_lazy_load = 0, `make up SERVER_CONFIG=eager`): a dictionary that
// does not load fails its CREATE.
func EagerDictionaries(tb testing.TB, env Env) bool {
	tb.Helper()
	var v string
	if err := Open(tb, env).QueryRowContext(context.Background(),
		"SELECT value FROM system.server_settings WHERE name = 'dictionaries_lazy_load'").Scan(&v); err != nil {
		tb.Fatalf("read dictionaries_lazy_load: %v", err)
	}

	return v == "0" || v == "false"
}

// Scalar returns the value of the single row and column of query q on db.
func Scalar[T any](tb testing.TB, db *sql.DB, q string, args ...any) T {
	tb.Helper()
	return ScalarContext[T](tb.Context(), tb, db, q, args...)
}

func ScalarContext[T any](ctx context.Context, tb testing.TB, db *sql.DB, q string, args ...any) T {
	tb.Helper()
	var v T
	if err := db.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
		tb.Fatalf("%s: %v", q, err)
	}

	return v
}

// Strings returns the first column of the rows of query q on db.
func Strings(tb testing.TB, db *sql.DB, q string, args ...any) []string {
	tb.Helper()
	rows, err := db.QueryContext(context.Background(), q, args...)
	if err != nil {
		tb.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			tb.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		tb.Fatal(err)
	}

	return out
}
