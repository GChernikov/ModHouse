//go:build integration

// Helpers shared by the integration tests of the root package (also by the files with
// the corpus, fault and cross tags). Which fixture to start from:
//
//   - newFixture (install_integration_test.go): core and reports, migrations,
//     repeatables, schema.lock; install, adopt, rollback, the lock;
//   - shopFS (dump_integration_test.go): every dump kind; dump, schema refresh;
//   - graphFS, zooFS, flowFS: the object graph, many engines, a data flow through
//     MVs and RMVs.
//
// Test SQL writes @on where ON CLUSTER goes (chtest.Env.SQL); testEngine connects an
// Engine for the topology under test.
package modhouse_test

import (
	"database/sql"
	"math/rand/v2"
	"os"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
)

// scratchDatabases gives schema refresh its second scratch database (the proof).
func scratchDatabases(t *testing.T, env chtest.Env) modhouse.Option {
	t.Helper()

	return modhouse.WithScratch(chtest.Scratch(t, env))
}

// testEngine connects an Engine to db for the topology under test, with the variables
// of the shop and a second scratch database.
func testEngine(t *testing.T, env chtest.Env, db *sql.DB, fsys fstest.MapFS, opts ...modhouse.Option) *modhouse.Engine {
	t.Helper()
	base := []modhouse.Option{
		modhouse.WithAppliedBy("test"),
		modhouse.WithVars(modhouse.Vars{"CH_DB": dbName(t, db), "CH_PASSWORD": "modhouse", "KAFKA_BROKERS": "kafka:9092"}),
		modhouse.WithDump(modhouse.DumpConfig{DatabaseVar: "CH_DB"}),
		scratchDatabases(t, env),
	}
	if env.IsCluster() {
		base = append(base, modhouse.WithTopology(modhouse.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	}
	eng, err := modhouse.New(db, fsys, append(base, opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return eng
}

func dbName(t *testing.T, db *sql.DB) string {
	t.Helper()
	var name string
	if err := db.QueryRowContext(t.Context(), "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}

	return name
}

func execOK(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, db *sql.DB, table string) uint64 {
	t.Helper()
	var n uint64
	if err := db.QueryRowContext(t.Context(), "SELECT count() FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}

	return n
}

func serverVersion(t *testing.T, db *sql.DB) string {
	t.Helper()
	var v string
	if err := db.QueryRowContext(t.Context(), "SELECT version()").Scan(&v); err != nil {
		t.Fatal(err)
	}

	return v
}

// seed returns the random seed of a mutation test: MODHOUSE_TEST_SEED, or a new one,
// logged to reproduce a failure.
func seed(t *testing.T) uint64 {
	t.Helper()
	s, err := strconv.ParseUint(os.Getenv("MODHOUSE_TEST_SEED"), 10, 64)
	if err != nil {
		s = rand.Uint64()
	}
	t.Logf("MODHOUSE_TEST_SEED=%d", s)

	return s
}
