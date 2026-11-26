//go:build integration && fault

package engine_test

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestReplicaDown (replicated topology): with ch4 stopped and inactive, a migration
// runs on the active replicas and is recorded (the quorum of the journal is a majority);
// a run does not wait for ch4, whose lag the log of the database keeps. Started again,
// ch4 applies the log in its order: it has the column of the migration, and verify
// passes on it. It stops a server, so it runs alone (suite fault, MODHOUSE_TEST_COMPOSE).
func TestReplicaDown(t *testing.T) {
	env := chtest.LoadEnv(t)
	compose := os.Getenv("MODHOUSE_TEST_COMPOSE")
	if !env.IsReplicated() || compose == "" {
		t.Skip("needs the replicated topology and MODHOUSE_TEST_COMPOSE")
	}
	dbEnv, db := chtest.NewDatabase(t, env)
	name := dbEnv.Database()
	v1 := shopLocks(t, env, replicatedFS(t, env, false))
	v2 := shopLocks(t, env, replicatedFS(t, env, true))
	install(t, testEngine(t, env, db, v1))

	run(t, compose+" stop -t 1 ch4")
	t.Cleanup(func() { run(t, compose+" up -d --wait ch4") }) // whatever happens
	waitActive(t, db, "ch4", false)

	start := time.Now()
	install(t, testEngine(t, env, db, v2))
	if d := time.Since(start); d > time.Minute {
		t.Errorf("the migration took %s with ch4 down", d)
	}
	if n := executed(t, db, 20260201000000); n != 1 {
		t.Fatalf("executed %d times", n)
	}
	install(t, testEngine(t, env, db, v2)) // nothing to do, no wait for ch4

	run(t, compose+" up -d --wait ch4")
	waitActive(t, db, "ch4", true)
	ch4 := onReplica(t, env, 3, name)
	deadline := time.Now().Add(time.Minute)
	for !hasCountry(t, ch4) {
		if time.Now().After(deadline) {
			t.Fatal("ch4: no column country a minute after it is back")
		}
		time.Sleep(time.Second)
	}
	rep, err := testEngine(t, env, ch4, v2).Verify(t.Context())
	if err != nil || !rep.OK() {
		t.Fatalf("verify on ch4: %+v, %v", rep, err)
	}
}

// waitActive waits up to 90 s until the replica host of the database of db is active
// (or inactive) with no lag behind its log.
func waitActive(t *testing.T, db *sql.DB, host string, active bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		var ok bool
		flag := 0
		if active {
			flag = 1
		}
		q := "SELECT count() = 1 FROM system.clusters WHERE cluster = currentDatabase() AND host_name = ? AND is_active = ?"
		if active {
			q += " AND replication_lag = 0"
		}
		if err := db.QueryRowContext(t.Context(), q, host, flag).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not active = %v after 90 s", host, active)
		}
		time.Sleep(time.Second)
	}
}
