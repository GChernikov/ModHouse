//go:build integration

package engine_test

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	model "github.com/gchernikov/modhouse/internal/project"
)

// journalSQL is a small table in the shape of the journal of a migrator.
const journalSQL = "CREATE TABLE journal@on (version Int64, applied Bool, at DateTime DEFAULT now()) " +
	"ENGINE = @replicated(journal) ORDER BY version"

// dataEnv is the environment of a test of initial data: one shard.
func dataEnv(t *testing.T) chtest.Env {
	t.Helper()
	env := chtest.LoadEnv(t)
	if env.Shards > 1 {
		t.Skip("initial data is refused on several shards (TestInitialDataShards)")
	}

	return env
}

// dataModule is a module j that declares the initial data of tables.
func dataModule(tables ...string) fstest.MapFS {
	return fstest.MapFS{"j/module.yaml": file("objects:\n  " +
		strings.Join(tables, ": {initial_data: true}\n  ") + ": {initial_data: true}\n")}
}

// dumpedData creates the objects of statements in a new database and returns the module j
// that a dump makes of it, with the initial data of tables.
func dumpedData(t *testing.T, env chtest.Env, tables []string, statements ...string) (*sql.DB, fstest.MapFS) {
	t.Helper()
	db := chtest.Database(t, env)
	for _, s := range statements {
		execOK(t, db, env.SQL(s))
	}
	fsys := dataModule(tables...)
	config := engine.DumpConfig{DatabaseVar: "CH_DB"}
	if env.IsReplicated() {
		config.ReplicatedArgs = "omit" // the database chooses the path
	}
	d, err := testEngine(t, env, db, fsys, engine.WithDump(config)).Dump(t.Context(), "j")
	if err != nil {
		t.Fatal(err)
	}

	return db, withDump(fsys, d)
}

// allRows returns the rows of a table on every replica, as literals.
func allRows(t *testing.T, env chtest.Env, db *sql.DB, table string) []string {
	t.Helper()
	from := table
	if env.Replicas() > 1 {
		from = "clusterAllReplicas('{cluster}', " + dbName(t, db) + "." + table + ")"
	}

	return chtest.Strings(t, db, "SELECT toString(tuple(*)) AS r FROM "+from+" ORDER BY r")
}

// TestInitialData: every supported type comes back as it was, duplicates, NULL and an
// empty table too; the file does not depend on the order or the parts the rows were
// inserted in, and the source keeps its rows.
func TestInitialData(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	create := "CREATE TABLE every@on (i8 Int8, i64 Int64, i256 Int256, u64 UInt64, u256 UInt256, d Decimal(76, 20), " +
		"b Bool, s String, f FixedString(4), id UUID, day Date, day32 Date32, at DateTime('Europe/Berlin'), " +
		"at3 DateTime64(3), at9 DateTime64(9, 'Europe/Berlin'), e Enum8('a' = 1, 'b\\'x' = 2), " +
		"n Nullable(String), lc LowCardinality(Nullable(String)), a Array(Nullable(Int64)), aa Array(Array(String)), " +
		"`odd ``name` String, made DateTime DEFAULT now()) ENGINE = @replicated(every) ORDER BY i8"
	big := "(-128, -9223372036854775808, '-57896044618658097711785492504343953926634992332820282019728792003956564819968', " +
		"18446744073709551615, '115792089237316195423570985008687907853269984665640564039457584007913129639935', " +
		"'12345678901234567890123456789012345678901234567890123456.01234567890123456789', true, " +
		"'q\"\\'\\\\\\n\\t\\0/é${CH_DB}?$1', 'ab', '61f0c404-5cb3-11e7-907b-a6006ad3dba0', '2149-06-06', '1900-01-01', " +
		"1761436800, '2299-12-31 23:59:59.999', toDateTime64('2025-10-26 00:00:00.123456789', 9, 'UTC'), 'b\\'x', " +
		"NULL, CAST(NULL AS Nullable(String)), [1, NULL, -1], [[], ['', 'x']], 'v', '2020-01-02 03:04:05')"
	small := "(1, 0, 0, 0, 0, 0, false, '\\xff\\xfe', '\\0\\0\\0\\0', '00000000-0000-0000-0000-000000000000', 0, " +
		"'2299-12-31', 1761440400, 0, toDateTime64('2025-10-26 01:00:00.123456789', 9, 'UTC'), 'a', " +
		"'', 'null', [], [], '', 0)"
	empty := "CREATE TABLE nothing@on (id UInt64) ENGINE = @replicated(nothing) ORDER BY id"
	other := "CREATE TABLE other@on (id UInt64) ENGINE = @replicated(other) ORDER BY id"
	tables := []string{"every", "nothing"}

	src, fsys := dumpedData(t, env, tables, create, empty, other, "INSERT INTO other VALUES (1)",
		"INSERT INTO every VALUES "+strings.Join([]string{big, small, small}, ", "))
	before := allRows(t, env, src, "every")
	_, again := dumpedData(t, env, tables, create, empty, other,
		"INSERT INTO every SETTINGS insert_deduplication_token = 'a' VALUES "+small,
		"INSERT INTO every SETTINGS insert_deduplication_token = 'b' VALUES "+small,
		"INSERT INTO every SETTINGS insert_deduplication_token = 'c' VALUES "+big)
	for _, p := range []string{"j/data/every.jsonl", "j/data/nothing.jsonl", "j/schema.lock"} {
		if !bytes.Equal(fsys[p].Data, again[p].Data) {
			t.Errorf("%s depends on the order of the rows:\n%s\n---\n%s", p, fsys[p].Data, again[p].Data)
		}
	}
	if n := len(fsys["j/data/nothing.jsonl"].Data); n != 0 || fsys["j/data/other.jsonl"] != nil {
		t.Errorf("the file of an empty table has %d bytes; that of an undeclared one: %v", n, fsys["j/data/other.jsonl"])
	}

	db := chtest.Database(t, env)
	res, err := testEngine(t, env, db, fsys).InstallSchema(t.Context(), engine.Modules("j"))
	if err != nil {
		t.Fatal(err)
	}
	want(t, "result", *res, engine.SchemaInstall{
		Database: dbName(t, db), Outcome: engine.SchemaInstalled, Modules: []string{"j"}, Objects: 3,
		InitialData: []engine.DataTable{{Object: "every", Rows: 3}, {Object: "nothing"}},
	})
	diffOK(t, src, db)
	want(t, "rows", allRows(t, env, db, "every"), before)
	want(t, "rows of the replicas", len(before), 3*env.Replicas())
	want(t, "rows of an undeclared table", len(allRows(t, env, db, "other")), 0)
	want(t, "rows of the source", allRows(t, env, src, "every"), before)
	execOK(t, db, "INSERT INTO nothing VALUES (1)")
}

// TestInitialDataReplacing: the duplicates of a key come back, where the engine would
// merge them.
func TestInitialDataReplacing(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	eng := strings.Replace(env.SQL("@replicated(journal)"), "MergeTree", "ReplacingMergeTree", 1)
	src, fsys := dumpedData(t, env, []string{"journal"},
		"CREATE TABLE journal@on (version String, at UInt64) ENGINE = "+eng+" ORDER BY version",
		"INSERT INTO journal SETTINGS optimize_on_insert = 0 VALUES ('1', 1), ('1', 2), ('1', 2), ('2', 1)")
	db := chtest.Database(t, env)
	if _, err := testEngine(t, env, db, fsys).InstallSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	want(t, "rows", allRows(t, env, db, "journal"), allRows(t, env, src, "journal"))
	want(t, "duplicates", len(allRows(t, env, db, "journal")), 4*env.Replicas())
}

// TestInitialDataReplicatedDatabase: a Replicated database on one shard: the rows are
// inserted once and reach the other replica; a table that does not replicate is refused.
func TestInitialDataReplicatedDatabase(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	if !env.IsCluster() {
		t.Skip("needs two replicas of one shard")
	}
	env.Topology = "replicated"
	src, fsys := dumpedData(t, env, []string{"journal"}, journalSQL,
		"INSERT INTO journal VALUES (1, true, 0), (2, false, 0), (2, false, 0)")
	db := chtest.Database(t, env)
	if _, err := testEngine(t, env, db, fsys).InstallSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	want(t, "rows", allRows(t, env, db, "journal"), allRows(t, env, src, "journal"))
	want(t, "rows of the replicas", len(allRows(t, env, db, "journal")), 6)

	local := chtest.Database(t, env)
	execOK(t, local, "CREATE TABLE journal (version Int64) ENGINE = MergeTree ORDER BY version")
	if _, err := testEngine(t, env, local, dataModule("journal")).Dump(t.Context(), "j"); err == nil ||
		!strings.Contains(err.Error(), "engine MergeTree does not replicate") {
		t.Errorf("a table of one replica: %v", err)
	}
}

// TestInitialDataTinyLog: a journal in a table of a single server.
func TestInitialDataTinyLog(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	create := "CREATE TABLE journal@on (version Int64, dirty UInt8, sequence UInt64) ENGINE = TinyLog"
	if env.Topology != "single" {
		db := chtest.Database(t, env)
		execOK(t, db, env.SQL(create))
		_, err := testEngine(t, env, db, dataModule("journal")).Dump(t.Context(), "j")
		if err == nil || !strings.Contains(err.Error(), "engine TinyLog does not replicate") {
			t.Errorf("a table of one replica: %v", err)
		}

		return
	}
	src, fsys := dumpedData(t, env, []string{"journal"}, create, "INSERT INTO journal VALUES (2, 1, 5), (2, 0, 6)",
		"INSERT INTO journal VALUES (1, 0, 4)")
	db := chtest.Database(t, env)
	if _, err := testEngine(t, env, db, fsys).InstallSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	want(t, "rows", allRows(t, env, db, "journal"), allRows(t, env, src, "journal"))
}

// TestInitialDataDumpRefused: what cannot be restored exactly is not dumped.
func TestInitialDataDumpRefused(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	table := func(columns, rest string) string {
		return "CREATE TABLE journal@on (" + columns + ") ENGINE = @replicated(journal) ORDER BY version" + rest
	}
	exclude := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", Exclude: []string{"jour*"}})
	local := "ENGINE = Memory"
	for name, c := range map[string]struct {
		sql  []string
		opts []engine.Option
		run  []engine.RunOption
		fs   fstest.MapFS
		want string
	}{
		"no table": {want: "the database has no such table"},
		"excluded": {sql: []string{journalSQL}, opts: []engine.Option{exclude}, want: "dump.exclude leaves the table out"},
		"partial":  {sql: []string{journalSQL}, run: []engine.RunOption{engine.Objects("journal")}, want: "dump the whole module"},
		"two owners": {
			sql: []string{journalSQL}, want: "module k declares it too",
			fs: fstest.MapFS{"k/module.yaml": file("objects: {journal: {initial_data: true}}\n")},
		},
		"another module": {
			sql: []string{journalSQL}, want: "not one of module j",
			fs: fstest.MapFS{"k/schema/journal.sql": file(env.SQL(journalSQL))},
		},
		"one replica": {
			sql: []string{journalSQL}, want: "replicas: one is not supported",
			fs: fstest.MapFS{"j/module.yaml": file("objects: {journal: {initial_data: true, replicas: one}}\n")},
		},
		"an engine":    {sql: []string{"CREATE TABLE journal@on (version UInt64) " + local}, want: `engine "Memory" is not supported`},
		"a view":       {sql: []string{"CREATE VIEW journal@on AS SELECT 1 AS version"}, want: "is not supported"},
		"a float":      {sql: []string{table("version UInt64, f Float64", "")}, want: "column f has the type Float64"},
		"a tuple":      {sql: []string{table("version UInt64, t Array(Tuple(a UInt8))", "")}, want: "column t has the type Tuple"},
		"an alias":     {sql: []string{table("version UInt64, n UInt64 ALIAS version", "")}, want: "column n is ALIAS"},
		"materialized": {sql: []string{table("version UInt64, n UInt64 MATERIALIZED 1", "")}, want: "column n is MATERIALIZED"},
		"a ttl":        {sql: []string{table("version UInt64, d Date", " TTL d + INTERVAL 1 DAY")}, want: "TTL"},
		"a reader": {
			sql:  []string{journalSQL, "CREATE VIEW latest@on AS SELECT max(version) AS v FROM journal"},
			want: "latest references the table",
		},
		"a trigger": {
			sql: []string{
				journalSQL, "CREATE TABLE copy@on (version Int64) ENGINE = @replicated(copy) ORDER BY version",
				"CREATE MATERIALIZED VIEW copy_mv@on TO copy AS SELECT version FROM journal",
			},
			want: "copy_mv references the table",
		},
		"a writer": {
			sql: []string{
				journalSQL, "CREATE TABLE src@on (version Int64) ENGINE = @replicated(src) ORDER BY version",
				"CREATE MATERIALIZED VIEW src_mv@on TO journal AS SELECT version FROM src",
			},
			want: "src_mv references the table",
		},
		"rows": {
			sql:  []string{journalSQL, "INSERT INTO journal SELECT number, true, 0 FROM numbers(10001)"},
			want: "has 10001 rows, the limit is 10000",
		},
		"bytes": {
			sql: []string{
				table("version UInt64, s String", ""),
				"INSERT INTO journal SELECT number, repeat('x', 900000) FROM numbers(5)",
			},
			want: "more than 4194304 bytes",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			for _, s := range c.sql {
				execOK(t, db, env.SQL(s))
			}
			fsys := dataModule("journal")
			maps.Copy(fsys, c.fs)
			d, err := testEngine(t, env, db, fsys, c.opts...).Dump(t.Context(), "j", c.run...)
			if d != nil || err == nil || errcode.Code(err) != "dump_refused" || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want a refusal with %q", err, c.want)
			}
		})
	}
}

// TestInitialDataShards: which shard a row belongs to is not known, so a cluster of
// several is refused by dump and by install.
func TestInitialDataShards(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.Shards < 2 {
		t.Skip("needs two shards")
	}
	db := chtest.Database(t, env)
	execOK(t, db, env.SQL(journalSQL))
	fsys := dataModule("journal")
	_, err := testEngine(t, env, db, fsys).Dump(t.Context(), "j")
	if err == nil || !strings.Contains(err.Error(), "shards, initial data is for one") {
		t.Errorf("dump: %v", err)
	}
	d, err := testEngine(t, env, db, fstest.MapFS{"j/module.yaml": file("")}).Dump(t.Context(), "j")
	if err != nil {
		t.Fatal(err)
	}
	o := d.Lock.Objects["journal"]
	o.InitialData = &model.InitialData{SHA256: model.DataDigest(o.DDL, nil)}
	d.Lock.Objects["journal"] = o
	d.InitialData = []engine.DataFile{{DataTable: engine.DataTable{Object: "journal"}}}
	target := chtest.Database(t, env)
	_, err = testEngine(t, env, target, withDump(fsys, d)).InstallSchema(t.Context())
	if err == nil || !strings.Contains(err.Error(), "shards, initial data is for one") {
		t.Errorf("install: %v", err)
	}
	want(t, "objects", len(objectsOf(t, target)), 0)
}

// TestInitialDataArtifact: files that are not those of the lock are refused before
// anything is created.
func TestInitialDataArtifact(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	_, base := dumpedData(t, env, []string{"journal"}, journalSQL, "INSERT INTO journal VALUES (1, true, 0), (2, true, 0)",
		"CREATE TABLE late@on (id UInt64) ENGINE = @replicated(late) ORDER BY id")
	const data, lock = "j/data/journal.jsonl", "j/schema.lock"
	replaced := func(p, from, to string) func(fstest.MapFS) {
		return func(fsys fstest.MapFS) {
			text := string(fsys[p].Data)
			if !strings.Contains(text, from) {
				panic(p + " has no " + from)
			}
			fsys[p] = file(strings.Replace(text, from, to, 1))
		}
	}
	for name, c := range map[string]struct {
		change func(fstest.MapFS)
		want   string
	}{
		"a missing file":  {func(f fstest.MapFS) { delete(f, data) }, "journal.jsonl is missing"},
		"a changed value": {replaced(data, `"version":"2"`, `"version":"3"`), "does not match schema.lock"},
		"an empty file":   {func(f fstest.MapFS) { f[data] = file("") }, "does not match schema.lock"},
		"another number":  {replaced(lock, "rows: 2", "rows: 3"), "does not match schema.lock"},
		"another type":    {replaced(lock, "`version` Int64", "`version` Int32"), "does not match schema.lock"},
		"another file":    {func(f fstest.MapFS) { f["j/data/old.jsonl"] = file("{}\n") }, "old.jsonl belongs to no table"},
		"not declared": {
			func(f fstest.MapFS) { f["j/module.yaml"] = file("") }, "module j does not declare it",
		},
		"declared later": {
			func(f fstest.MapFS) {
				f["j/module.yaml"] = file("objects: {journal: {initial_data: true}, late: {initial_data: true}}\n")
			}, "declares initial_data of late, schema.lock has none",
		},
		"bytes": {
			func(f fstest.MapFS) { f[data] = file(strings.Repeat("x", model.MaxDataBytes+1)) }, "is over the limit",
		},
		"rows": {
			func(f fstest.MapFS) { f[data] = file(strings.Repeat("\n", model.MaxDataRows+1)) }, "is over the limit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := chtest.Database(t, env)
			fsys := maps.Clone(base)
			c.change(fsys)
			res, err := testEngine(t, env, db, fsys).InstallSchema(t.Context())
			if res != nil || err == nil || errcode.Code(err) != "artifact_refused" || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %+v %v, want a refusal with %q", res, err, c.want)
			}
			want(t, "objects", len(objectsOf(t, db)), 0)
		})
	}
}

// TestInitialDataIncomplete: a file that fits its lock and gives other rows, or none, is
// no installed schema, and no message has a value of a row.
func TestInitialDataIncomplete(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	_, base := dumpedData(t, env, []string{"journal"}, journalSQL, "INSERT INTO journal VALUES (1, true, 0)")
	for name, c := range map[string]struct{ from, to, code string }{
		"another value of the server": {`"version":"1"`, `"version":"01"`, "verify_failed"},
		"a refused insert":            {`"version":"1"`, `"version":"hunter2"`, "sql_failed"},
		"an unknown column":           {`"version":"1"`, `"version":"1","hunter2":1`, "sql_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fsys := maps.Clone(base)
			content := strings.Replace(string(fsys["j/data/journal.jsonl"].Data), c.from, c.to, 1)
			fsys["j/data/journal.jsonl"] = file(content)
			l, err := model.ParseLock(fsys["j/schema.lock"].Data)
			if err != nil {
				t.Fatal(err)
			}
			l.Objects["journal"].InitialData.SHA256 = model.DataDigest(l.Objects["journal"].DDL, []byte(content))
			fsys["j/schema.lock"] = file(string(l.Marshal()))
			db := chtest.Database(t, env)
			var log bytes.Buffer
			eng := testEngine(t, env, db, fsys, engine.WithLogger(slog.New(slog.NewTextHandler(&log,
				&slog.HandlerOptions{Level: slog.LevelDebug}))))
			res, err := eng.InstallSchema(t.Context())
			if err == nil || res == nil || res.Outcome != engine.SchemaIncomplete || errcode.Code(err) != c.code {
				t.Fatalf("got %+v %v, want %s", res, err, c.code)
			}
			if strings.Contains(err.Error()+log.String()+fmt.Sprint(res), "hunter2") {
				t.Errorf("a value of a row is shown: %v\n%s", err, log.String())
			}
			var full *engine.TargetNotEmptyError
			if _, err := eng.InstallSchema(t.Context()); !errors.As(err, &full) {
				t.Errorf("the next run: %v", err)
			}
		})
	}
}

// TestInitialDataOtherCommands: a command that would leave the rows out changes nothing;
// those that only read work.
func TestInitialDataOtherCommands(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	src, fsys := dumpedData(t, env, []string{"journal"}, journalSQL, "INSERT INTO journal VALUES (1, true, 0)")
	db := chtest.Database(t, env)
	eng, source := testEngine(t, env, db, fsys), testEngine(t, env, src, fsys)
	ctx := t.Context()
	for name, run := range map[string]func() error{
		"plan":        func() error { _, err := eng.Plan(ctx); return err },
		"install":     func() error { _, err := eng.Install(ctx); return err },
		"adopt":       func() error { _, err := source.Adopt(ctx); return err },
		"scratch":     func() error { return eng.InstallScratch(ctx) },
		"refresh":     func() error { _, err := eng.RefreshSchemas(ctx); return err },
		"consistency": func() error { return eng.InstallScratch(ctx, engine.Modules("j")) },
		"render":      func() error { _, err := eng.Render(ctx, nil); return err },
	} {
		if err := run(); err == nil || errcode.Code(err) != "artifact_refused" ||
			!strings.Contains(err.Error(), "only schema install restores initial data") {
			t.Errorf("%s: %v", name, err)
		}
	}
	want(t, "objects", len(objectsOf(t, db)), 0)
	want(t, "objects of the source", objectsOf(t, src), []string{"journal"})
	if err := source.CheckSchemaLock(ctx); err != nil {
		t.Errorf("the DDL of the source against the lock: %v", err)
	}
}

// TestInitialDataGrants: without the right to insert or to read the rows back nothing is
// created.
func TestInitialDataGrants(t *testing.T) {
	t.Parallel()
	env := dataEnv(t)
	if env.Topology != "single" {
		t.Skip("the preflight is the same in every topology")
	}
	_, fsys := dumpedData(t, env, []string{"journal"}, journalSQL, "INSERT INTO journal VALUES (1, true, 0)")
	f := &fixture{env: env, db: chtest.Database(t, env)}
	db := f.newUser(t, "", "SHOW, CREATE TABLE ON @db.*", "SELECT ON system.*")
	_, err := testEngine(t, env, db, fsys).InstallSchema(t.Context())
	var pe *engine.PreflightError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "missing grant INSERT ON") ||
		!strings.Contains(err.Error(), "missing grant SELECT ON") {
		t.Errorf("got %v", err)
	}
	want(t, "objects", slices.DeleteFunc(objectsOf(t, f.db), func(string) bool { return false }), []string(nil))
	f.exec(t, "GRANT INSERT, SELECT ON "+dbName(t, f.db)+".journal TO u_"+dbName(t, f.db))
	if _, err := testEngine(t, env, db, fsys).InstallSchema(t.Context()); err != nil {
		t.Errorf("with these two grants: %v", err)
	}
}
