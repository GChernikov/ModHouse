// Package chtest provides helpers for integration tests against a real ClickHouse
// started by `make up-single` or `make up-cluster`.
//
// Environment:
//
//	MODHOUSE_TEST_DSN       clickhouse://user:password@host:port/database
//	MODHOUSE_TEST_TOPOLOGY  single (default) | cluster
//	MODHOUSE_TEST_CLUSTER   cluster name for cluster topology (default "modhouse")
package chtest

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	// Registers the "clickhouse" database/sql driver.
	_ "github.com/ClickHouse/clickhouse-go/v2"
)

// Env describes the ClickHouse under test.
type Env struct {
	DSN      string
	Topology string
	Cluster  string
}

// IsCluster reports whether the tests run against a cluster.
func (e Env) IsCluster() bool { return e.Topology == "cluster" }

// LoadEnv reads the environment; the test is skipped when MODHOUSE_TEST_DSN is not set.
func LoadEnv(tb testing.TB) Env {
	tb.Helper()

	dsn := os.Getenv("MODHOUSE_TEST_DSN")
	if dsn == "" {
		tb.Skip("MODHOUSE_TEST_DSN is not set; start ClickHouse with `make up-single` or `make up-cluster`")
	}

	env := Env{DSN: dsn, Topology: os.Getenv("MODHOUSE_TEST_TOPOLOGY"), Cluster: os.Getenv("MODHOUSE_TEST_CLUSTER")}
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
