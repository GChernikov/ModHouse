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
package chtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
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
}

// IsCluster reports whether the tests run against a cluster.
func (e Env) IsCluster() bool { return e.Topology == "cluster" }

// OnCluster is " ON CLUSTER '{cluster}'" in cluster topology, "" otherwise.
func (e Env) OnCluster() string {
	if e.IsCluster() {
		return " ON CLUSTER '{cluster}'"
	}

	return ""
}

// SQL fills the placeholders of test SQL for the topology under test: @on is
// OnCluster, @cluster the cluster of a Distributed table ({cluster}, or default on a
// single server).
func (e Env) SQL(s string) string {
	cluster := "default"
	if e.IsCluster() {
		cluster = "{cluster}"
	}

	return strings.NewReplacer("@on", e.OnCluster(), "@cluster", cluster).Replace(s)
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
		HTTPURL: os.Getenv("MODHOUSE_TEST_HTTP_URL"),
	}
	if env.Topology == "" {
		env.Topology = "single"
	}
	if env.Cluster == "" {
		env.Cluster = "modhouse"
	}

	return env
}

// Open connects to the database under test and closes the connection when the test ends.
func Open(tb testing.TB, env Env) *sql.DB {
	tb.Helper()

	db, err := sql.Open("clickhouse", env.DSN)
	if err != nil {
		tb.Fatalf("open %s: %v", env.DSN, err)
	}
	tb.Cleanup(func() { _ = db.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
	_, db := NewDatabase(tb, env)

	return db
}

// NewDatabase is Database that also returns the environment of the new database (its
// DSN).
func NewDatabase(tb testing.TB, env Env) (Env, *sql.DB) {
	tb.Helper()

	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		tb.Fatal(err)
	}

	return NamedDatabase(tb, env, "test_"+hex.EncodeToString(b[:]))
}

// NamedDatabase is NewDatabase with a given name, dropped first if it exists: a name
// only one test uses.
func NamedDatabase(tb testing.TB, env Env, name string) (Env, *sql.DB) {
	tb.Helper()

	admin := Open(tb, env)
	onCluster := ""
	if env.IsCluster() {
		onCluster = " ON CLUSTER '" + env.Cluster + "'"
	}
	quoted := sqlfile.QuoteName(name)
	ctx := context.Background()
	drop := "DROP DATABASE IF EXISTS " + quoted + onCluster + " SYNC"
	if _, err := admin.ExecContext(ctx, drop); err != nil {
		tb.Fatalf("drop database %s: %v", name, err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+quoted+onCluster); err != nil {
		tb.Fatalf("create database: %v", err)
	}
	tb.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), drop); err != nil {
			tb.Logf("drop database %s: %v", name, err)
		}
	})

	u, err := url.Parse(env.DSN)
	if err != nil {
		tb.Fatalf("parse DSN: %v", err)
	}
	u.Path = "/" + name
	dbEnv := env
	dbEnv.DSN = u.String()

	return dbEnv, Open(tb, dbEnv)
}

// Scratch returns a factory of scratch databases on the server under test
// (modhouse.NewDatabase), made as config.ScratchDatabases makes them (testenv).
func Scratch(tb testing.TB, env Env) func(context.Context) (*sql.DB, func() error, error) {
	tb.Helper()
	e := &testenv.Env{Admin: Open(tb, env), Open: Opener(env)}
	if env.IsCluster() {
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
		u, err := url.Parse(env.DSN)
		if err != nil {
			return nil, err
		}
		u.Path = "/" + database
		db, err := sql.Open("clickhouse", u.String())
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
