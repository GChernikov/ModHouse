//go:build integration

package modhouse_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
)

// shop is a module with every dump kind except sinks: replicated table (cluster),
// dictionary with a hidden password, view, MV, RMV, Kafka source and its MV.
func shopFS(env chtest.Env) fstest.MapFS {
	on, engine := "", func(string) string { return "MergeTree" }
	if env.IsCluster() {
		on = " ON CLUSTER '{cluster}'"
		engine = func(name string) string {
			return "ReplicatedMergeTree('/clickhouse/{cluster}/{database}/" + name + "-{uuid}', '{replica}')"
		}
	}
	f := func(s string) *fstest.MapFile { return file(strings.ReplaceAll(s, "@on", on)) }

	return fstest.MapFS{
		"shop/schema/orders.sql": f("CREATE TABLE IF NOT EXISTS orders@on (id UInt64, amount Decimal(18, 2)) " +
			"ENGINE = " + engine("orders") + " ORDER BY id"),
		"shop/schema/orders_daily.sql": f("CREATE TABLE IF NOT EXISTS orders_daily@on (n UInt64) " +
			"ENGINE = MergeTree ORDER BY n"),
		"shop/schema/orders_total.sql": f("CREATE TABLE IF NOT EXISTS orders_total@on (id UInt64, amount Decimal(18, 2)) " +
			"ENGINE = SummingMergeTree ORDER BY id"),
		"shop/schema/orders_dict.sql": f("CREATE DICTIONARY IF NOT EXISTS orders_dict@on (id UInt64, amount Decimal(18, 2)) " +
			"PRIMARY KEY id SOURCE(CLICKHOUSE(DB '${CH_DB}' USER 'default' PASSWORD '${CH_PASSWORD}' QUERY '\n" +
			"    SELECT id, amount\n    FROM `${CH_DB}`.orders\n')) " +
			"LIFETIME(300) LAYOUT(HASHED())"),
		"shop/schema/orders_v.sql": f("CREATE OR REPLACE VIEW orders_v@on AS SELECT id, amount FROM orders " +
			"WHERE amount > 0"),
		"shop/schema/orders_mv.sql": f("CREATE MATERIALIZED VIEW IF NOT EXISTS orders_mv@on TO orders_total " +
			"AS SELECT id, amount FROM orders"),
		"shop/schema/orders_rmv.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS orders_rmv " +
			"REFRESH EVERY 1 HOUR APPEND TO orders_daily AS SELECT count() AS n FROM orders"),
		"shop/schema/kafka/orders_queue.sql": f("CREATE TABLE IF NOT EXISTS orders_queue@on (id UInt64, amount Decimal(18, 2)) " +
			"ENGINE = Kafka SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'orders', " +
			"kafka_group_name = 'shop', kafka_format = 'JSONEachRow'"),
		"shop/schema/kafka/orders_queue_mv.sql": f("CREATE MATERIALIZED VIEW IF NOT EXISTS orders_queue_mv@on TO orders " +
			"AS SELECT id, amount FROM orders_queue"),
		"shop/migrations/20260101000000_orders.sql": f("CREATE TABLE IF NOT EXISTS orders@on (id UInt64) " +
			"ENGINE = " + engine("orders") + " ORDER BY id"),
	}
}

func dbName(t *testing.T, db *sql.DB) string {
	t.Helper()
	var name string
	if err := db.QueryRowContext(t.Context(), "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}

	return name
}

// shopEngine connects an Engine to db with the variables of the shop.
func shopEngine(t *testing.T, env chtest.Env, db *sql.DB, fsys fstest.MapFS, opts ...modhouse.Option) *modhouse.Engine {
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

// withDump returns fsys with schema/ and schema.lock of module replaced by the dump.
func withDump(fsys fstest.MapFS, d *modhouse.Dump) fstest.MapFS {
	out := maps.Clone(fsys)
	for p := range out {
		if strings.HasPrefix(p, d.Module+"/schema/") {
			delete(out, p)
		}
	}
	for _, f := range d.Files {
		out[d.Module+"/schema/"+f.Path] = file(string(f.Content))
	}
	out[d.Module+"/schema.lock"] = file(string(d.Lock.Marshal()))

	return out
}

// restorePasswords writes the placeholder of the password where a dump of a live
// database has the server's '[HIDDEN]': the step of the author (rule hidden_password).
func restorePasswords(d *modhouse.Dump) {
	for i, f := range d.Files {
		d.Files[i].Content = bytes.ReplaceAll(f.Content, []byte("PASSWORD '[HIDDEN]'"), []byte("PASSWORD '${CH_PASSWORD}'"))
	}
}

// withLocks returns fsys with the schema.lock of every module with schema files as
// schema refresh writes it, from a scratch database (engine connects an Engine to a
// database): install takes its order from the lock.
func withLocks(t *testing.T, env chtest.Env, fsys fstest.MapFS,
	engine func(db *sql.DB, fsys fstest.MapFS) *modhouse.Engine,
) fstest.MapFS {
	t.Helper()
	eng := engine(chtest.Database(t, env), fsys)
	p, err := eng.Load()
	if err != nil {
		t.Fatal(err)
	}
	ds, err := eng.RefreshSchemas(context.Background())
	if err != nil {
		t.Fatalf("schema refresh for the locks: %v", err)
	}
	out := maps.Clone(fsys)
	for _, d := range ds {
		out[path.Join(p.Module(d.Module).Dir, "schema.lock")] = file(string(d.Lock.Marshal()))
	}

	return out
}

// shopLocks is withLocks with shopEngine.
func shopLocks(t *testing.T, env chtest.Env, fsys fstest.MapFS, opts ...modhouse.Option) fstest.MapFS {
	t.Helper()

	return withLocks(t, env, fsys, func(db *sql.DB, fsys fstest.MapFS) *modhouse.Engine {
		return shopEngine(t, env, db, fsys, opts...)
	})
}

func diffOK(t *testing.T, a, b *sql.DB) {
	t.Helper()
	rep, err := modhouse.Diff(context.Background(), a, b, modhouse.StateTables{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("databases differ: only source %v, only target %v, different %+v", rep.OnlySource, rep.OnlyTarget,
			rep.Different)
	}
}

func TestDumpReproducesSchema(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := context.Background()
	a := chtest.Database(t, env)
	fsys := shopLocks(t, env, shopFS(env))
	if _, err := shopEngine(t, env, a, fsys).Install(ctx); err != nil {
		t.Fatal(err)
	}

	d, err := shopEngine(t, env, a, fsys).Dump(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(d.Files))
	kinds := make([]string, 0, len(d.Files))
	for _, f := range d.Files {
		paths = append(paths, "shop/schema/"+f.Path)
		kinds = append(kinds, f.Object+":"+f.Kind)
	}
	var want []string
	for p := range fsys {
		if strings.HasPrefix(p, "shop/schema/") {
			want = append(want, p)
		}
	}
	slices.Sort(want)
	if !slices.Equal(paths, want) {
		t.Fatalf("dumped files:\n got %v\nwant %v\nkinds %v", paths, want, kinds)
	}
	for _, f := range d.Files {
		if strings.Contains(string(f.Content), dbName(t, a)) {
			t.Fatalf("%s contains the database name:\n%s", f.Path, f.Content)
		}
	}

	// A live database has no history: the password is the server's '[HIDDEN]', which
	// the author replaces (rule hidden_password). Then the dump installs into another
	// database with the same DDL, and the lock computed there is the same.
	if dict := string(d.Files[slices.IndexFunc(d.Files, func(f modhouse.DumpFile) bool {
		return f.Object == "orders_dict"
	})].Content); !strings.Contains(dict, "PASSWORD '[HIDDEN]'") {
		t.Fatalf("dictionary without the hidden password:\n%s", dict)
	}
	restorePasswords(d)
	b := chtest.Database(t, env)
	dumped := withDump(fsys, d)
	if _, err := shopEngine(t, env, b, dumped).Install(ctx); err != nil {
		t.Fatalf("install dump: %v", err)
	}
	diffOK(t, a, b)
	// Normalisation strips database prefixes everywhere, so check that the dumped
	// dictionary still resolves its source table.
	dict := string(dumped["shop/schema/orders_dict.sql"].Data)
	if !strings.Contains(dict, "FROM `${CH_DB}`.orders\n") {
		t.Fatalf("dictionary query not preserved:\n%s", dict)
	}
	for _, q := range []string{
		"INSERT INTO orders (id, amount) VALUES (7, 1.5)",
		"SYSTEM RELOAD DICTIONARY orders_dict", // loaded at CREATE on a server with eager dictionaries
	} {
		if _, err := b.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	var amount string
	if err := b.QueryRowContext(t.Context(), "SELECT toString(dictGet('orders_dict', 'amount', toUInt64(7)))").
		Scan(&amount); err != nil || amount != "1.5" {
		t.Fatalf("dictGet from the dumped dictionary: %q, %v", amount, err)
	}
	again, err := shopEngine(t, env, b, dumped).Dump(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Lock.Objects, d.Lock.Objects) {
		t.Fatalf("lock differs between databases:\n%s\n%s", again.Lock.Marshal(), d.Lock.Marshal())
	}

	// Write replaces schema/ and the lock on disk.
	dir := t.TempDir()
	stale := filepath.Join(dir, "schema", "old", "gone.sql")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Write(filepath.Join(dir, "schema"), filepath.Join(dir, "schema.lock")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(stale)); !os.IsNotExist(err) {
		t.Fatalf("stale folder kept: %v", err)
	}
	disk := fstest.MapFS{}
	err = filepath.WalkDir(dir, func(p string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		disk["shop/"+filepath.ToSlash(rel)] = file(string(data))

		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for p, f := range dumped {
		if strings.HasPrefix(p, "shop/schema") && !bytes.Equal(disk[p].Data, f.Data) {
			t.Fatalf("%s on disk differs", p)
		}
	}
}

func TestVerifyMissingAndPlacement(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := context.Background()
	db := chtest.Database(t, env)
	fsys := shopLocks(t, env, shopFS(env))
	eng := shopEngine(t, env, db, fsys)
	if _, err := eng.Install(ctx); err != nil {
		t.Fatal(err)
	}
	rep, err := eng.Verify(ctx)
	if err != nil || !rep.OK() || len(rep.Modules[0].Present) != 9 {
		t.Fatalf("verify after install: %+v, %v", rep, err)
	}

	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec("DROP VIEW orders_v") // on one replica only in cluster topology
	_, err = eng.Install(ctx)
	var verr *modhouse.VerifyError
	if !errors.As(err, &verr) || !modhouse.IsFinding(err) {
		t.Fatalf("want VerifyError from auto-verify, got %v", err)
	}
	m := verr.Report.Modules[0]
	if env.IsCluster() {
		want := []modhouse.Misplacement{{Object: "orders_v", Expected: modhouse.ReplicasAll, Hosts: 1, Replicas: 2, Shards: 1}}
		if !slices.Equal(m.Misplaced, want) || len(m.Missing) != 0 {
			t.Fatalf("misplaced %+v missing %v", m.Misplaced, m.Missing)
		}
		// An RMV on every replica is misplaced too.
		exec("CREATE MATERIALIZED VIEW orders_rmv2 ON CLUSTER '{cluster}' REFRESH EVERY 1 HOUR APPEND TO orders_daily " +
			"AS SELECT count() AS n FROM orders")
		fsys["shop/schema/orders_rmv2.sql"] = file("CREATE MATERIALIZED VIEW IF NOT EXISTS orders_rmv2 " +
			"REFRESH EVERY 1 HOUR APPEND TO orders_daily AS SELECT count() AS n FROM orders")
		rep, err = shopEngine(t, env, db, fsys).Verify(ctx)
		if err != nil || !slices.Contains(rep.Modules[0].Misplaced,
			modhouse.Misplacement{Object: "orders_rmv2", Expected: modhouse.ReplicasOne, Hosts: 2, Replicas: 2, Shards: 1}) {
			t.Fatalf("rmv on all replicas: %+v, %v", rep, err)
		}
		delete(fsys, "shop/schema/orders_rmv2.sql") // not in schema.lock: install refuses it
	} else if !slices.Equal(m.Missing, []string{"orders_v"}) {
		t.Fatalf("missing %v", m.Missing)
	}

	if _, err := eng.Install(ctx, modhouse.NoVerify()); err != nil {
		t.Fatalf("install with NoVerify: %v", err)
	}
}

func TestRefreshSchemaMakesConsistencyPass(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := context.Background()
	base := shopLocks(t, env, shopFS(env))
	on := ""
	if env.IsCluster() {
		on = " ON CLUSTER '{cluster}'"
	}
	head := maps.Clone(base)
	head["shop/migrations/20260102000000_status.sql"] = file("ALTER TABLE orders" + on +
		" ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new'")
	head["shop/migrations/20260103000000_refunds.sql"] = file("CREATE TABLE IF NOT EXISTS refunds" + on +
		" (id UInt64) ENGINE = MergeTree ORDER BY id")

	scratch := chtest.Database(t, env)
	d, err := one(shopEngine(t, env, scratch, head).RefreshSchemas(ctx, modhouse.BaseFS(base), modhouse.Modules("shop")))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(d.Files, func(f modhouse.DumpFile) bool { return f.Path == "refunds.sql" }) {
		t.Fatalf("new table not dumped: %+v", d.Files)
	}
	if _, err := one(shopEngine(t, env, scratch, head).RefreshSchemas(ctx, modhouse.BaseFS(base), modhouse.Modules("shop"))); !errors.Is(err,
		modhouse.ErrDatabaseNotEmpty) {
		t.Fatalf("want ErrDatabaseNotEmpty, got %v", err)
	}
	refreshed := withDump(head, d)
	// upgraded installs schema(base) + migrations(HEAD as fsys) into a new database.
	upgraded := func(t *testing.T, fsys fstest.MapFS) *sql.DB {
		t.Helper()
		db := chtest.Database(t, env)
		for _, step := range []fstest.MapFS{base, fsys} {
			if _, err := shopEngine(t, env, db, step).Install(t.Context()); err != nil {
				t.Fatal(err)
			}
		}

		return db
	}

	// schema(base) + migrations(HEAD) == schema(HEAD) after the refresh.
	t.Run("consistent after refresh", func(t *testing.T) {
		t.Parallel()
		fresh := chtest.Database(t, env)
		if _, err := shopEngine(t, env, fresh, refreshed).Install(t.Context()); err != nil {
			t.Fatal(err)
		}
		diffOK(t, upgraded(t, refreshed), fresh)
	})

	t.Run("different before refresh", func(t *testing.T) {
		t.Parallel()
		stale := chtest.Database(t, env)
		if _, err := shopEngine(t, env, stale, head).Install(t.Context()); err != nil {
			t.Fatal(err)
		}
		rep, err := modhouse.Diff(t.Context(), upgraded(t, refreshed), stale, modhouse.StateTables{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rep.OnlySource, []string{"refunds"}) || len(rep.Different) != 1 ||
			rep.Different[0].Object != "orders" {
			t.Fatalf("diff before refresh: %+v", rep)
		}
	})

	// The refreshed lock lets a database migrated by another tool be adopted.
	t.Run("adopt with the refreshed lock", func(t *testing.T) {
		t.Parallel()
		adoptable := chtest.Database(t, env)
		// The schema files in the order of the lock, as a dry run plans them.
		plan, err := shopEngine(t, env, adoptable, refreshed).Install(t.Context(), modhouse.DryRun())
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range append(slices.Clone(plan.Modules[0].Schema), plan.Tail.Objects...) {
			if _, err := adoptable.ExecContext(t.Context(), f.SQL); err != nil {
				t.Fatalf("%s: %v", f.Path, err)
			}
		}
		if _, err := shopEngine(t, env, adoptable, refreshed).Adopt(t.Context()); err != nil {
			t.Fatalf("adopt with the refreshed lock: %v", err)
		}
	})
}
