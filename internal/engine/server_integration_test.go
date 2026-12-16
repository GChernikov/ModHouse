//go:build integration

package engine_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// newUser creates a user (on every replica in cluster topology) with the given
// settings and grants, dropped when the test ends, and connects it to the database
// of f.
func (f *fixture) newUser(t *testing.T, settings string, grants ...string) *sql.DB {
	t.Helper()
	db := dbName(t, f.db)
	user := "u_" + db
	on := f.env.OnCluster()
	q := "CREATE USER " + user + on + " IDENTIFIED WITH plaintext_password BY 'p'"
	if settings != "" {
		q += " SETTINGS " + settings
	}
	f.exec(t, q)
	t.Cleanup(func() { _, _ = f.db.ExecContext(context.Background(), "DROP USER IF EXISTS "+user+on) })
	for _, g := range grants {
		f.exec(t, "GRANT"+on+" "+strings.ReplaceAll(g, "@db", db)+" TO "+user)
	}
	u, err := url.Parse(f.env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	u.User, u.Path = url.UserPassword(user, "p"), "/"+db

	return chtest.Open(t, chtest.Env{DSN: u.String()})
}

// TestPreflightMissingMacro: a macro of an engine argument that no replica defines
// fails the install before the first statement; nothing is created, not even the
// state tables.
func TestPreflightMissingMacro(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withoutSchemaLock() // schema refresh fails the same preflight
	f.fs["core/schema/01_table/users.sql"] = f.sql("CREATE TABLE IF NOT EXISTS users%s (id UInt64) " +
		"ENGINE = ReplicatedMergeTree('/clickhouse/{database}/users/{no_such_macro}', '{replica}') ORDER BY id")
	_, err := f.engine(t).Install(t.Context())
	var pe *engine.PreflightError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "{no_such_macro}") {
		t.Fatalf("want a preflight error naming the macro, got %v", err)
	}
	if f.env.IsCluster() && !strings.Contains(err.Error(), "ch1, ch2") {
		t.Fatalf("want both replicas named: %v", err)
	}
	want(t, "tables", f.tables(t), []string(nil))
	var n uint64
	if err := f.db.QueryRowContext(t.Context(), "SELECT count() FROM system.tables "+
		"WHERE database = currentDatabase()").Scan(&n); err != nil || n != 0 {
		t.Fatalf("objects created: %d %v", n, err)
	}
}

// TestPreflightMissingGrant: a user without CREATE DICTIONARY fails before the first
// statement, with every missing grant listed.
func TestPreflightMissingGrant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs = fstest.MapFS{
		"m/schema/01_table/t.sql": f.sql("CREATE TABLE IF NOT EXISTS t%s (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/schema/02_dict/d.sql": f.sql("CREATE DICTIONARY IF NOT EXISTS d%s (id UInt64) PRIMARY KEY id " +
			"SOURCE(NULL()) LIFETIME(0) LAYOUT(FLAT())"),
	}
	conn := f.newUser(t, "", "INSERT, CREATE TABLE, ALTER, DROP ON @db.*", "SELECT, CLUSTER, REMOTE ON *.*")
	topo := engine.Topology{}
	if f.env.IsCluster() {
		topo.Cluster = "{cluster}"
	}
	eng, err := engine.New(conn, f.fs, engine.WithTopology(topo), engine.SkipProjectErrors("schema_lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Install(t.Context())
	var pe *engine.PreflightError
	if !errors.As(err, &pe) || len(pe.Problems) != 1 || !strings.Contains(err.Error(), "CREATE DICTIONARY ON") {
		t.Fatalf("want a preflight error with the dictionary grant, got %v", err)
	}
	want(t, "tables", f.tables(t), []string(nil))
}

// TestUnknownCluster: a cluster that is not in system.clusters fails every operation
// with the server, before anything runs.
func TestUnknownCluster(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs = fstest.MapFS{"m/migrations/20260101000000_x.sql": file("SELECT 1")}
	eng, err := engine.New(f.db, f.fs, engine.WithTopology(engine.Topology{Cluster: "no_such_cluster"}),
		engine.SkipProjectErrors("schema_lock"))
	if err != nil {
		t.Fatal(err)
	}
	var uc *engine.UnknownClusterError
	if _, err := eng.Install(t.Context()); !errors.As(err, &uc) || uc.Name != "no_such_cluster" {
		t.Fatalf("want an unknown cluster, got %v", err)
	}
	// A cluster built from macros is expanded first; an undefined macro is named.
	eng, err = engine.New(f.db, f.fs, engine.WithTopology(engine.Topology{Cluster: "{no_such_macro}_x"}),
		engine.SkipProjectErrors("schema_lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Plan(t.Context()); err == nil || !strings.Contains(err.Error(), "no_such_macro") {
		t.Fatalf("want the undefined macro, got %v", err)
	}
}

// TestPreflightReplicatedDatabase: a database with engine Replicated is refused.
func TestPreflightReplicatedDatabase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if !f.env.IsCluster() {
		t.Skip("needs the macros of the cluster")
	}
	db := dbName(t, f.db) + "_r"
	f.exec(t, "CREATE DATABASE "+db+" ON CLUSTER '{cluster}' ENGINE = Replicated('/modhouse_test/"+db+"', '{shard}', '{replica}')")
	t.Cleanup(func() {
		_, _ = f.db.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+db+" ON CLUSTER '{cluster}' SYNC")
	})
	u, err := url.Parse(f.env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + db
	conn := chtest.Open(t, chtest.Env{DSN: u.String()})
	eng, err := engine.New(conn, f.fs, engine.WithTopology(engine.Topology{Cluster: "{cluster}"}),
		engine.SkipProjectErrors("schema_lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Install(context.Background())
	var pe *engine.PreflightError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "engine Replicated") {
		t.Fatalf("want the Replicated database refused, got %v", err)
	}
}

// TestSetRefused: a SET in a file is a validation error (rule no_set); with the rule
// turned off the file is refused before anything runs.
func TestSetRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withoutSchemaLock()
	f.fs = fstest.MapFS{
		"a/schema/01_table/lc.sql": f.sql("SET allow_suspicious_low_cardinality_types = 1;\n" +
			"CREATE TABLE IF NOT EXISTS lc%s (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY tuple()"),
	}
	var ve *engine.ValidationError
	if _, err := f.engine(t).Install(t.Context()); !errors.As(err, &ve) || ve.Violations[0].Rule != "no_set" {
		t.Fatalf("want a no_set violation, got %v", err)
	}
	_, err := f.engine(t, engine.SkipProjectErrors("no_set")).Install(t.Context())
	if !errors.Is(err, engine.ErrSet) || !strings.Contains(err.Error(), "a/schema/01_table/lc.sql: line 1") {
		t.Fatalf("want the SET refused, got %v", err)
	}
	want(t, "tables", f.tables(t), []string(nil))
}

// TestDumpIndependentOfProfile: a user whose profile changes the display settings
// gets the same dump and lock as the default profile.
func TestDumpIndependentOfProfile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.fs = fstest.MapFS{
		"m/schema/01_table/t.sql": f.sql("CREATE TABLE IF NOT EXISTS t%s (id UInt64, " +
			"p Tuple(a UInt8, b String), m Map(String, Tuple(x UInt8, y UInt8))) ENGINE = MergeTree ORDER BY id"),
		"m/schema/03_view/v.sql": f.sql("CREATE OR REPLACE VIEW v%s AS SELECT id, p FROM t"),
	}
	install(t, f.engine(t))
	grants := []string{"SELECT, SHOW ON @db.*"}
	if f.env.IsCluster() {
		// A live dump must now prove that the connected catalog is complete.
		// Give the reader only the additional cluster metadata/remote grants.
		grants = append(grants, "SELECT ON system.macros", "SELECT ON system.clusters",
			"SELECT ON system.tables", "SELECT ON system.one", "REMOTE ON *.*")
	}
	conn := f.newUser(t, "print_pretty_type_names = 1, show_table_uuid_in_table_create_query_if_not_nil = 1, "+
		"format_display_secrets_in_show_and_select = 1", grants...)
	var pretty string
	if err := conn.QueryRowContext(t.Context(), "SELECT getSetting('print_pretty_type_names')").Scan(&pretty); err != nil {
		t.Fatal(err)
	}
	if pretty != "true" && pretty != "1" {
		t.Fatalf("control: profile setting not in effect: %q", pretty)
	}

	ctx := t.Context()
	a, err := f.engine(t).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	topo := engine.Topology{}
	if f.env.IsCluster() {
		topo.Cluster = "{cluster}"
	}
	eng, err := engine.New(conn, f.fs, engine.WithTopology(topo), engine.SkipProjectErrors("schema_lock"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := eng.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Lock.Marshal(), b.Lock.Marshal()) {
		t.Fatalf("locks differ:\n%s\n---\n%s", a.Lock.Marshal(), b.Lock.Marshal())
	}
	for i := range a.Files {
		if !bytes.Equal(a.Files[i].Content, b.Files[i].Content) {
			t.Fatalf("%s differs:\n%s\n---\n%s", a.Files[i].Path, a.Files[i].Content, b.Files[i].Content)
		}
	}
}

// TestDDLMarkedForTheQueue: distributed DDL sent by modhouse carries its marker in the
// settings of the queue entry, which is how unfinished DDL of the database is found.
func TestDDLMarkedForTheQueue(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if !f.env.IsCluster() {
		t.Skip("needs cluster topology")
	}
	install(t, f.engine(t))
	// The entries in Keeper (state.UnfinishedDDL reads them there): "settings: …,
	// log_comment = '{…}'" in their text.
	marker := `log_comment = '{"tool":"modhouse","database":"` + dbName(t, f.db) + `"`
	var state, user uint64
	err := f.db.QueryRowContext(t.Context(), `SELECT
    countIf(position(value, ?) > 0 AND position(value, '"file":') = 0),
    countIf(position(value, ?) > 0 AND position(value, '"file":"core/') > 0)
FROM system.zookeeper WHERE path = ?`, marker, marker, engine.DefaultDDLQueuePath).Scan(&state, &user)
	if err != nil {
		t.Fatal(err)
	}
	if state == 0 || user == 0 {
		t.Fatalf("marked queue entries: state DDL %d, user SQL %d", state, user)
	}
}
