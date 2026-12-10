//go:build integration

package engine

import (
	"bytes"
	"context"
	"database/sql"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// Research gate for enabling replicated engines in independent refresh. The
// existing canonical DDL comparison deliberately ignores Keeper arguments.
// Check real metadata rather than treating a successful Diff as replication
// equivalence. All three databases are disposable cluster fixtures.
func TestIndependentSchemaReplicatedKeeperFacts(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() || env.Shards != 1 {
		t.Skip("one-shard ON CLUSTER topology only")
	}
	ctx := t.Context()
	const args = "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'"
	const definition = " (id UInt64) ENGINE = ReplicatedMergeTree("
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	remote := func(e chtest.Env) *sql.DB {
		t.Helper()
		e.DSN = env.ReplicaDSN(t, 1, e.Database())
		return chtest.Open(t, e)
	}
	type keeper struct {
		path, replica, uuid string
	}
	read := func(db *sql.DB) keeper {
		t.Helper()
		var k keeper
		if err := db.QueryRowContext(ctx, "SELECT zookeeper_path, replica_name FROM system.replicas WHERE database = currentDatabase() AND table = 'events'").Scan(&k.path, &k.replica); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, "SELECT toString(uuid) FROM system.tables WHERE database = currentDatabase() AND name = 'events'").Scan(&k.uuid); err != nil {
			t.Fatal(err)
		}
		return k
	}
	checkGroup := func(e chtest.Env, k1, k2 keeper) {
		t.Helper()
		if k1.path != k2.path || k1.replica == k2.replica || k1.replica == "" || k2.replica == "" ||
			k1.uuid != k2.uuid || !strings.Contains(k1.path, "/"+e.Database()+"/events-") ||
			!strings.HasSuffix(k1.path, k1.uuid) {
			t.Fatalf("unexpected Keeper topology for %s: %+v %+v", e.Database(), k1, k2)
		}
	}
	sourceEnv, a := chtest.NewDatabase(t, env)
	ar := remote(sourceEnv)
	exec(a, env.SQL("CREATE TABLE events@on"+definition+args+") ORDER BY id"))
	ka, kar := read(a), read(ar)
	checkGroup(sourceEnv, ka, kar)

	// Generate a portable definition through the existing server-to-file path.
	// An explicit path template with database and UUID is required here; do
	// not reuse the concrete source Keeper path or infer a missing template.
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	topology := WithTopology(Topology{Cluster: "{cluster}", InsertQuorum: env.Replicas()})
	config := WithDump(DumpConfig{ReplicatedArgs: args})
	e, err := New(a, fsys, topology, config)
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || !strings.Contains(string(d.Files[0].Content), args) ||
		strings.Contains(string(d.Files[0].Content), ka.path) {
		t.Fatal("dump did not retain explicit portable Keeper template")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	targetEnv, b := chtest.NewDatabase(t, env)
	if sourceEnv.Database() == targetEnv.Database() {
		t.Fatal("scratch database must be distinct")
	}
	br := remote(targetEnv)
	target, err := New(b, staged, topology, config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	kb, kbr := read(b), read(br)
	checkGroup(targetEnv, kb, kbr)
	if ka.path == kb.path || ka.uuid == kb.uuid {
		t.Fatal("source and scratch share a replication identity")
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	// Verify isolation using actual rows, not just path strings.
	exec(a, "INSERT INTO events VALUES (11)")
	exec(ar, "SYSTEM SYNC REPLICA events")
	if n := chtest.Scalar[uint64](t, ar, "SELECT count() FROM events"); n != 1 {
		t.Fatal("source replicas do not share their data")
	}
	if n := chtest.Scalar[uint64](t, b, "SELECT count() FROM events"); n != 0 {
		t.Fatal("source data leaked into scratch")
	}
	exec(b, "INSERT INTO events VALUES (22)")
	exec(br, "SYSTEM SYNC REPLICA events")
	if n := chtest.Scalar[uint64](t, br, "SELECT count() FROM events WHERE id = 22"); n != 1 {
		t.Fatal("scratch replicas do not share their data")
	}
	if n := chtest.Scalar[uint64](t, a, "SELECT count() FROM events WHERE id = 22"); n != 0 {
		t.Fatal("scratch data leaked into source")
	}

	// A heterogeneous replication topology can still have identical DDL on
	// every node after canonicalization. Both paths below are isolated from
	// the source and scratch; neither is a real source path. Local CREATE
	// cannot use {uuid} in Atomic, so use separate database-scoped literals.
	brokenEnv, bad := chtest.NewDatabase(t, env)
	badr := remote(brokenEnv)
	exec(bad, "CREATE TABLE events"+definition+"'/clickhouse/independent-research/{database}/left', '{replica}') ORDER BY id")
	exec(badr, "CREATE TABLE events"+definition+"'/clickhouse/independent-research/{database}/right', '{replica}') ORDER BY id")
	kbad, kbadr := read(bad), read(badr)
	if kbad.path == kbadr.path {
		t.Fatal("broken fixture unexpectedly shares Keeper path")
	}
	for _, pair := range [][2]*sql.DB{{a, b}, {ar, br}, {a, bad}, {ar, badr}, {bad, badr}} {
		report, err := Diff(ctx, pair[0], pair[1])
		if err != nil || !report.OK() || len(report.Unverified) != 0 {
			t.Fatalf("expected canonical DDL to ignore replication identity: %+v %v", report, err)
		}
	}
	t.Log("portable Keeper template produced disjoint source and scratch groups; actual rows replicated only within each group")
	t.Log("canonical Diff accepted both replicas of the deliberately split Keeper group; replication identity requires separate proof")
}

func TestIndependentSchemaReplicatedCluster(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() || env.Shards != 1 {
		t.Skip("one-shard ON CLUSTER topology only")
	}
	ctx := t.Context()
	sourceEnv, a := chtest.NewDatabase(t, env)
	remoteEnv := sourceEnv
	remoteEnv.DSN = env.ReplicaDSN(t, 1, sourceEnv.Database())
	ar := chtest.Open(t, remoteEnv)
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(a, env.SQL("CREATE TABLE events@on (id UInt64) ENGINE = ReplicatedMergeTree("+independentKeeperArgs+") ORDER BY id"))
	exec(a, "INSERT INTO events VALUES (11)")
	exec(ar, "SYSTEM SYNC REPLICA events")
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	topology := WithTopology(Topology{Cluster: "{cluster}", InsertQuorum: env.Replicas()})
	attempts := 0
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		attempts++
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}
	newEngine := func(db *sql.DB, project fstest.MapFS, args string) *Engine {
		t.Helper()
		e, err := New(db, project, topology, WithDump(DumpConfig{ReplicatedArgs: args}), WithScratch(scratch))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	refuse := func(e *Engine, vars Vars, reason string) {
		t.Helper()
		before := attempts
		d, v, err := e.independentSchemas(ctx, vars, independentScope{})
		if d != nil || v != nil || err == nil || !strings.Contains(err.Error(), reason) || attempts != before {
			t.Fatalf("expected refusal %q before scratch, got %v (attempts=%d want=%d)", reason, err, attempts, before)
		}
	}
	refuse(newEngine(a, fsys, ""), nil, "explicit safe Keeper template")
	refuse(newEngine(a, fsys, "'/unsafe/shared/path', '{replica}'"), nil, "explicit safe Keeper template")
	e := newEngine(a, fsys, independentKeeperArgs)
	d, vars, err := e.independentSchemas(ctx, nil, independentScope{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 || len(d[0].Files) != 1 || !strings.Contains(string(d[0].Files[0].Content), independentKeeperArgs) {
		t.Fatal("portable replicated definition missing")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, d)
	if err != nil {
		t.Fatal(err)
	}
	repeat, _, err := newEngine(a, current, independentKeeperArgs).independentSchemas(ctx, vars, independentScope{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeat[0].Lock.Marshal(), d[0].Lock.Marshal()) ||
		!bytes.Equal(repeat[0].Files[0].Content, d[0].Files[0].Content) {
		t.Fatal("replicated schema changed on repeat")
	}
	for _, db := range []*sql.DB{a, ar} {
		if n := chtest.Scalar[uint64](t, db, "SELECT count() FROM events WHERE id = 11"); n != 1 {
			t.Fatal("source data changed during reverse proof")
		}
	}
	// A split replication group has equal canonical DDL but incompatible
	// physical identities. It must fail before any scratch is created.
	badEnv, bad := chtest.NewDatabase(t, env)
	badRemoteEnv := badEnv
	badRemoteEnv.DSN = env.ReplicaDSN(t, 1, badEnv.Database())
	badr := chtest.Open(t, badRemoteEnv)
	exec(bad, "CREATE TABLE events (id UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/independent-research/{database}/left', '{replica}') ORDER BY id")
	exec(badr, "CREATE TABLE events (id UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/independent-research/{database}/right', '{replica}') ORDER BY id")
	refuse(newEngine(bad, fsys, independentKeeperArgs), nil, "Keeper identity")
	t.Log("replicated refresh and repeat succeeded; source rows retained; unsafe template and split group refused before scratch")
}

func TestIndependentSchemaShardMacros(t *testing.T) {
	hosts := map[string]bool{"a": true, "b": true, "c": true, "d": true}
	shards := map[string]int{"a": 1, "b": 1, "c": 2, "d": 2}
	macros := map[string]independentReplicaMacro{
		"a": {cluster: "modhouse", shard: "01", replica: "a"},
		"b": {cluster: "modhouse", shard: "01", replica: "b"},
		"c": {cluster: "modhouse", shard: "02", replica: "c"},
		"d": {cluster: "modhouse", shard: "02", replica: "d"},
	}
	if err := independentShardMacros("modhouse", hosts, shards, macros); err != nil {
		t.Fatal(err)
	}
	if macros["a"].shardNum != 1 || macros["d"].shardNum != 2 {
		t.Fatal("configured shard identity lost")
	}
	for _, tc := range []struct {
		name, host, shard, replica, reason string
	}{
		{"split", "b", "03", "b", "different shard macros"},
		{"merged", "c", "01", "c", "shared shard macro"},
		{"duplicate replica", "c", "02", "a", "inconsistent shard or replica macros"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := maps.Clone(macros)
			bad[tc.host] = independentReplicaMacro{cluster: "modhouse", shard: tc.shard, replica: tc.replica}
			if err := independentShardMacros("modhouse", hosts, shards, bad); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("expected %q, got %v", tc.reason, err)
			}
		})
	}
}

func TestIndependentSchemaShardedReplication(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() || env.Shards != 2 || env.Replicas() != 4 {
		t.Skip("two-shard, four-replica ON CLUSTER topology only")
	}
	ctx := t.Context()
	sourceEnv, a := chtest.NewDatabase(t, env)
	nodes := func(e chtest.Env) []*sql.DB {
		t.Helper()
		out := make([]*sql.DB, 0, env.Replicas())
		for i := range env.Replicas() {
			remoteEnv := e
			remoteEnv.DSN = env.ReplicaDSN(t, i, e.Database())
			out = append(out, chtest.Open(t, remoteEnv))
		}
		return out
	}
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(a, env.SQL("CREATE TABLE events@on (id UInt64) ENGINE = ReplicatedMergeTree("+independentKeeperArgs+") ORDER BY id"))
	source := nodes(sourceEnv)
	// The CI fixture is ch1,ch2 in shard 1 and ch3,ch4 in shard 2.
	exec(source[0], "INSERT INTO events VALUES (11)")
	exec(source[2], "INSERT INTO events VALUES (22)")
	for _, db := range source {
		exec(db, "SYSTEM SYNC REPLICA events")
	}
	checkRows := func() {
		t.Helper()
		for i, db := range source {
			got := chtest.Scalar[uint64](t, db, "SELECT sum(id) FROM events")
			want := uint64(11)
			if i >= 2 {
				want = 22
			}
			if got != want {
				t.Fatalf("source node %d: expected shard-local sum %d, got %d", i, want, got)
			}
		}
	}
	checkRows()
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	topology := WithTopology(Topology{Cluster: "{cluster}", InsertQuorum: 2})
	attempts := 0
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		attempts++
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}
	newEngine := func(db *sql.DB, project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(db, project, topology, WithDump(DumpConfig{ReplicatedArgs: independentKeeperArgs}), WithScratch(scratch))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(a, fsys)
	d, vars, err := e.independentSchemas(ctx, nil, independentScope{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 1 || len(d[0].Files) != 1 || !strings.Contains(string(d[0].Files[0].Content), independentKeeperArgs) {
		t.Fatal("portable sharded schema missing")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, d)
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(a, current).independentSchemas(ctx, vars, independentScope{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated[0].Lock.Marshal(), d[0].Lock.Marshal()) ||
		!bytes.Equal(repeated[0].Files[0].Content, d[0].Files[0].Content) {
		t.Fatal("sharded schema changed on repeat")
	}
	checkRows()
	// Independent, database-scoped paths on every host give the same
	// canonical DDL, but do not form the intended shard groups.
	badEnv, bad := chtest.NewDatabase(t, env)
	for i, db := range nodes(badEnv) {
		q := "CREATE TABLE events (id UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/independent-research/{database}/node"
		q += string(rune('a'+i)) + "', '{replica}') ORDER BY id"
		exec(db, q)
	}
	before := attempts
	candidate, next, err := newEngine(bad, fsys).independentSchemas(ctx, nil, independentScope{})
	if candidate != nil || next != nil || err == nil || !strings.Contains(err.Error(), "Keeper identity") || attempts != before {
		t.Fatalf("expected per-shard group refusal before scratch, got %v", err)
	}
	t.Log("two-shard replicated refresh and repeat passed; source data remained shard-local; malformed physical groups refused")
}
