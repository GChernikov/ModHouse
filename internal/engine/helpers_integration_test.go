//go:build integration

// Helpers shared by the integration tests of the root package (also by the files with
// the corpus, fault and cross tags). Which fixture to start from:
//
//   - newFixture (install_integration_test.go): core and reports, migrations,
//     schema.lock; install, adopt, rollback, the lock;
//   - shopFS (testdata/shop, also the e2e tests): every dump kind; dump, schema
//     refresh;
//   - graphFS, zooFS, flowFS: the object graph, many engines, a data flow through
//     MVs and RMVs.
//
// Test SQL writes @on where ON CLUSTER goes and @replicated(NAME) for a replicated
// engine (chtest.Env.SQL); testEngine connects an Engine for the topology under test.
package engine_test

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// scratchDatabases gives schema refresh its second scratch database (the proof).
func scratchDatabases(t *testing.T, env chtest.Env) engine.Option {
	t.Helper()

	return engine.WithScratch(chtest.Scratch(t, env))
}

// testEngine connects an Engine to db for the topology under test, with the variables
// of the shop and a second scratch database.
func testEngine(t *testing.T, env chtest.Env, db *sql.DB, fsys fstest.MapFS, opts ...engine.Option) *engine.Engine {
	t.Helper()
	eng, err := engine.New(db, fsys, append(testOptions(t, env, dbName(t, db)), opts...)...)
	if err != nil {
		t.Fatal(err)
	}

	return eng
}

// testOptions are the options of testEngine with database (CH_DB, the database var of
// the dumps).
func testOptions(t *testing.T, env chtest.Env, database string) []engine.Option {
	t.Helper()
	opts := []engine.Option{
		engine.WithAppliedBy("test"),
		engine.WithVars(engine.Vars{
			"CH_DB": database, "CH_PASSWORD": "modhouse", "KAFKA_BROKERS": "kafka:9092", "TOPIC_PREFIX": "dev.",
		}),
		engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
		scratchDatabases(t, env),
	}
	switch {
	case env.IsCluster():
		opts = append(opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	case env.IsReplicated():
		opts = append(opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", Replicated: true}))
	}

	return opts
}

func dbName(t *testing.T, db *sql.DB) string {
	t.Helper()

	return chtest.Scalar[string](t, db, "SELECT currentDatabase()")
}

func execOK(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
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

// explain is err with the violations of a ValidationError.
func explain(err error) string {
	var ve *engine.ValidationError
	if !errors.As(err, &ve) {
		return err.Error()
	}
	var b strings.Builder
	b.WriteString(err.Error())
	for _, v := range ve.Violations {
		fmt.Fprintf(&b, "\n  %+v", v)
	}

	return b.String()
}
