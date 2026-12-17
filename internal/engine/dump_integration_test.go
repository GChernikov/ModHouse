//go:build integration

package engine_test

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
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// shopFS is the module testdata/shop (shared with the e2e tests), with every dump kind
// except sinks: replicated table (cluster), dictionary with a hidden password, view,
// MV, RMV, Kafka source and its MV.
func shopFS(t *testing.T, env chtest.Env) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for p, content := range env.Files(t, filepath.Join("..", "..", "testdata", "shop")) {
		out["shop/"+p] = file(content)
	}

	return out
}

// withDump returns fsys with schema/ and schema.lock of module replaced by the dump.
func withDump(fsys fstest.MapFS, d *engine.Dump) fstest.MapFS {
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

// withDumpVars is the option of the variables of testEngine for db and those the dump d
// wrote, with their values.
func withDumpVars(t *testing.T, db *sql.DB, d *engine.Dump) engine.Option {
	t.Helper()
	vars := engine.Vars{
		"CH_DB": dbName(t, db), "CH_PASSWORD": "modhouse", "KAFKA_BROKERS": "kafka:9092", "TOPIC_PREFIX": "dev.",
	}
	for _, v := range d.Portable.Variables {
		if _, ok := vars[v.Name]; !ok {
			vars[v.Name] = v.Value
		}
	}

	return engine.WithVars(vars)
}

// restorePasswords writes what migrations of module c wrote where a dump of a live
// database writes variables of its own: the placeholder of the password where the server
// hides it, the value of an address.
func restorePasswords(d *engine.Dump) {
	r := make([]string, 0, 2*len(d.Portable.Variables))
	for _, v := range d.Portable.Variables {
		switch {
		case v.Required && strings.HasSuffix(v.Place, "password"):
			r = append(r, "${"+v.Name+"}", "${CH_PASSWORD}")
		case strings.HasPrefix(v.Name, "c."): // a variable of the dump: its value
			r = append(r, "${"+v.Name+"}", strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(v.Value))
		}
	}
	rp := strings.NewReplacer(r...)
	for i, f := range d.Files {
		d.Files[i].Content = []byte(rp.Replace(string(f.Content)))
	}
	for name, o := range d.Lock.Objects {
		o.DDL = rp.Replace(o.DDL)
		d.Lock.Objects[name] = o
	}
}

// withLocks returns fsys with the schema.lock of every module with schema files as
// schema refresh writes it, from a scratch database (engine connects an Engine to a
// database): install takes its order from the lock.
func withLocks(t *testing.T, env chtest.Env, fsys fstest.MapFS,
	newEngine func(db *sql.DB, fsys fstest.MapFS) *engine.Engine,
) fstest.MapFS {
	t.Helper()
	eng := newEngine(chtest.Database(t, env), fsys)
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
func shopLocks(t *testing.T, env chtest.Env, fsys fstest.MapFS) fstest.MapFS {
	t.Helper()

	return withLocks(t, env, fsys, func(db *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return testEngine(t, env, db, fsys)
	})
}

func diffOK(t *testing.T, a, b *sql.DB) {
	t.Helper()
	rep, err := engine.Diff(context.Background(), a, b)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		t.Fatalf("databases differ: only source %v, only target %v, different %+v, view triggers %+v",
			rep.OnlySource, rep.OnlyTarget, rep.Different, rep.Fires)
	}
}

func TestDumpReproducesSchema(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	a := chtest.Database(t, env)
	fsys := shopLocks(t, env, shopFS(t, env))
	if _, err := testEngine(t, env, a, fsys).Install(ctx); err != nil {
		t.Fatal(err)
	}

	compareCatalogDDL(t, a)
	// A dump takes a module without a history.
	maps.DeleteFunc(fsys, func(p string, _ *fstest.MapFile) bool {
		return strings.HasPrefix(p, "shop/migrations/") || p == "shop/schema.lock"
	})
	d, err := testEngine(t, env, a, fsys).Dump(ctx, "shop")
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

	// A live database has no history: the server hides the password, and the dump keeps
	// the placeholder of the previous file there. Then the dump installs into another
	// database with the same DDL, and the lock computed there is the same.
	if dict := string(d.Files[slices.IndexFunc(d.Files, func(f engine.DumpFile) bool {
		return f.Object == "orders_dict"
	})].Content); !strings.Contains(dict, "PASSWORD '${CH_PASSWORD}'") {
		t.Fatalf("dictionary without the placeholder of its password:\n%s", dict)
	}
	b := chtest.Database(t, env)
	dumped := withDump(fsys, d)
	vars := withDumpVars(t, b, d)
	if _, err := testEngine(t, env, b, dumped, vars).Install(ctx); err != nil {
		t.Fatalf("install dump: %v", explain(err))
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
	again, err := testEngine(t, env, b, dumped, vars).Dump(ctx, "shop")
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
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := d.Write(root, "schema"); err != nil {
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
	ctx := t.Context()
	db := chtest.Database(t, env)
	fsys := shopLocks(t, env, shopFS(t, env))
	eng := testEngine(t, env, db, fsys)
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
	var verr *engine.VerifyError
	if !errors.As(err, &verr) || !errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("want VerifyError from auto-verify, got %v", err)
	}
	m := verr.Report.Modules[0]
	if env.IsCluster() {
		want := []engine.Misplacement{{
			Object: "orders_v", Expected: engine.ReplicasAll, Hosts: env.Replicas() - 1, Replicas: env.Replicas(),
			Shards: env.Shards,
		}}
		if !slices.Equal(m.Misplaced, want) || len(m.Missing) != 0 {
			t.Fatalf("misplaced %+v missing %v", m.Misplaced, m.Missing)
		}
		// An RMV on every replica is misplaced too.
		exec("CREATE MATERIALIZED VIEW orders_rmv2 ON CLUSTER '{cluster}' REFRESH EVERY 1 HOUR APPEND TO orders_daily " +
			"AS SELECT count() AS n FROM orders")
		fsys["shop/schema/orders_rmv2.sql"] = file("CREATE MATERIALIZED VIEW IF NOT EXISTS orders_rmv2 " +
			"REFRESH EVERY 1 HOUR APPEND TO orders_daily AS SELECT count() AS n FROM orders")
		rep, err = testEngine(t, env, db, fsys).Verify(ctx)
		if err != nil || !slices.Contains(rep.Modules[0].Misplaced,
			engine.Misplacement{
				Object: "orders_rmv2", Expected: engine.ReplicasOne, Hosts: env.Replicas(), Replicas: env.Replicas(),
				Shards: env.Shards,
			}) {
			t.Fatalf("rmv on all replicas: %+v, %v", rep, err)
		}
		delete(fsys, "shop/schema/orders_rmv2.sql") // not in schema.lock: install refuses it
	} else if !slices.Equal(m.Missing, []string{"orders_v"}) {
		t.Fatalf("missing %v", m.Missing)
	}

	if _, err := eng.Install(ctx, engine.NoVerify()); err != nil {
		t.Fatalf("install with NoVerify: %v", err)
	}
}

func TestRefreshSchemaMakesConsistencyPass(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	on := env.OnCluster()
	// A module depending on shop: refreshing shop alone does not install it, and its
	// objects are not expected in the scratch database.
	fsys := shopFS(t, env)
	fsys["reports/module.yaml"] = file("depends_on: [shop]")
	fsys["reports/schema/orders_count.sql"] = file("CREATE VIEW IF NOT EXISTS orders_count" + on +
		" AS SELECT count() AS n FROM orders")
	base := shopLocks(t, env, fsys)
	head := maps.Clone(base)
	head["shop/migrations/20260102000000_status.sql"] = file("ALTER TABLE orders" + on +
		" ADD COLUMN IF NOT EXISTS status LowCardinality(String) DEFAULT 'new'")
	head["shop/migrations/20260103000000_refunds.sql"] = file("CREATE TABLE IF NOT EXISTS refunds" + on +
		" (id UInt64) ENGINE = MergeTree ORDER BY id")

	scratch := chtest.Database(t, env)
	d, err := one(testEngine(t, env, scratch, head).RefreshSchemas(ctx, engine.BaseFS(base), engine.Modules("shop")))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(d.Files, func(f engine.DumpFile) bool { return f.Path == "refunds.sql" }) {
		t.Fatalf("new table not dumped: %+v", d.Files)
	}
	if _, err := one(testEngine(t, env, scratch, head).RefreshSchemas(ctx, engine.BaseFS(base), engine.Modules("shop"))); !errors.Is(err,
		engine.ErrDatabaseNotEmpty) {
		t.Fatalf("want ErrDatabaseNotEmpty, got %v", err)
	}
	refreshed := withDump(head, d)
	// consistency checks schema(base) + migrations(HEAD) == schema(HEAD) and schema.lock.
	consistency := func(t *testing.T, head fstest.MapFS) *check.ModuleConsistency {
		t.Helper()
		c := &check.Consistency{
			Base: base, Head: head, Options: testOptions(t, env, "unused"), Modules: []string{"shop"},
			NewDatabase: chtest.Scratch(t, env),
		}
		rep, err := c.Check(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		return &rep.Modules[0]
	}

	t.Run("consistent after refresh", func(t *testing.T) {
		t.Parallel()
		if m := consistency(t, refreshed); !m.OK() {
			t.Fatalf("not consistent after refresh: %v", m.Problems())
		}
	})

	// A fresh install runs the migrations the lock does not include, so the databases
	// agree; the lock does not.
	t.Run("different before refresh", func(t *testing.T) {
		t.Parallel()
		m := consistency(t, head)
		lock := strings.Join(m.SchemaLock, "\n")
		if m.OK() || !strings.Contains(lock, "not included by schema.lock") ||
			!strings.Contains(lock, "shop/orders: differs from a fresh install") {
			t.Fatalf("before refresh: %v", m.Problems())
		}
	})

	// The refreshed lock lets a database migrated by another tool be adopted, at the
	// baseline: without the migrations, none in schema.lock.
	t.Run("adopt with the refreshed lock", func(t *testing.T) {
		t.Parallel()
		adoptable := chtest.Database(t, env)
		// The schema files in the order of the lock, as a dry run plans them.
		plan, err := testEngine(t, env, adoptable, refreshed).Install(t.Context(), engine.DryRun(), engine.Modules("shop"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range append(slices.Clone(plan.Modules[0].Schema), plan.Tail.Objects...) {
			if _, err := adoptable.ExecContext(t.Context(), f.SQL); err != nil {
				t.Fatalf("%s: %v", f.Path, err)
			}
		}
		baseline := fstest.MapFS{}
		for p, f := range refreshed {
			if !strings.Contains(p, "/migrations/") {
				baseline[p] = f
			}
		}
		lock := regexp.MustCompile(`(?m)^migration: \d+\n`).ReplaceAll(refreshed["shop/schema.lock"].Data, nil)
		baseline["shop/schema.lock"] = &fstest.MapFile{Data: lock}
		if _, err := testEngine(t, env, adoptable, baseline).Adopt(t.Context(), engine.Modules("shop")); err != nil {
			t.Fatalf("adopt with the refreshed lock: %v", err)
		}
	})
}

// compareCatalogDDL is an experiment, not the production DDL equivalence proof.
// Compare the exact two representations first, then use the same server's
// formatter without canonical normalization or hidden-value matching. A mismatch
// is a counterexample to using graph.Create in place of ShowCreate as-is.
// Only object names, engines and counts are logged, never the DDL or credentials.
func compareCatalogDDL(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	g, err := ddl.ReadGraph(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var exact, formatted, different int
	for _, name := range g.Names() {
		if engine.DefaultStateTables().Has(name) {
			continue
		}
		o := g.Objects[name]
		show, err := ddl.ShowCreate(ctx, db, name)
		if err != nil {
			t.Fatalf("catalog experiment: SHOW CREATE failed for %s (%s)", name, o.Engine)
		}
		// In addition to the unmasked comparison below, check the exact lock
		// representation used by production, rather than Same's tolerant comparison.
		k := ddl.CanonicalizerForTables(db, g.Database, g.Tables())
		catalog, errA := k.Canonical(ctx, o.Create)
		reference, errB := k.Canonical(ctx, show)
		if errA != nil || errB != nil || catalog != reference {
			t.Errorf("catalog DDL: canonical mismatch: %s (%s)", name, o.Engine)
		}
		if o.Create == show {
			exact++
			continue
		}
		a, errA := ddl.Format(ctx, db, o.Create)
		b, errB := ddl.Format(ctx, db, show)
		if errA == nil && errB == nil && a == b {
			formatted++
			t.Logf("catalog DDL: formatting difference: %s (%s)", name, o.Engine)
			continue
		}
		different++
		t.Errorf("catalog DDL: different after formatting: %s (%s), catalog format failed=%v, show format failed=%v",
			name, o.Engine, errA != nil, errB != nil)
	}
	t.Logf("catalog DDL summary: exact=%d formatting-only=%d different=%d", exact, formatted, different)
}

// Include a wide range of DDL kinds and an ALTER, which on older servers can
// expose implicit indexes in SHOW CREATE. Test both catalog and independent SHOW CREATE.
func TestCatalogDDLExperiment(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	if err := testEngine(t, env, db, zooFS(env)).InstallScratch(t.Context()); err != nil {
		t.Fatal(err)
	}
	compareCatalogDDL(t, db)
	execOK(t, db, "CREATE TABLE catalog_altered (id UInt64, n UInt64) ENGINE = MergeTree ORDER BY id SETTINGS add_minmax_index_for_numeric_columns = 1")
	execOK(t, db, "ALTER TABLE catalog_altered ADD COLUMN extra UInt32")
	compareCatalogDDL(t, db)
}

// A live dump must not silently lose a refreshable view on another replica.
// Excluded or unselected objects do not make a deliberately narrower dump fail.
func TestDumpCompleteReplicaCatalog(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("needs a non-replicated database on two replicas")
	}
	ctx := t.Context()
	db := chtest.Database(t, env)
	other, err := sql.Open("clickhouse", env.ReplicaDSN(t, 1, dbName(t, db)))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	execOK(t, db, env.SQL("CREATE TABLE common@on (id UInt64) ENGINE = MergeTree ORDER BY id"))
	execOK(t, other, "CREATE MATERIALIZED VIEW remote_rmv REFRESH EVERY 1 HOUR APPEND TO common EMPTY AS SELECT toUInt64(1) AS id")
	fsys := fstest.MapFS{"g/module.yaml": file("")}
	full, err := testEngine(t, env, other, fsys).Dump(ctx, "g")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := full.Lock.Objects["remote_rmv"]; !ok {
		t.Fatal("the complete catalog lost the RMV")
	}
	fsys = withDump(fsys, full)
	d, err := testEngine(t, env, db, fsys).Dump(ctx, "g")
	var refused *engine.DumpRefusedError
	if d != nil || !errors.As(err, &refused) || !strings.Contains(err.Error(), "remote_rmv") {
		t.Fatalf("want refusal before writing a partial catalog, got %v, %v", d, err)
	}
	d, err = testEngine(t, env, db, fsys, engine.WithDump(engine.DumpConfig{
		DatabaseVar: "CH_DB", Exclude: []string{"remote_rmv"},
	})).Dump(ctx, "g")
	if err != nil || len(d.Lock.Objects) != 1 {
		t.Fatalf("excluded object: %v, %v", d, err)
	}
	target := chtest.Database(t, env)
	if _, err := testEngine(t, env, target, fsys).InstallSchema(ctx); err != nil {
		t.Fatal(err)
	}
	diffOK(t, other, target)
}
