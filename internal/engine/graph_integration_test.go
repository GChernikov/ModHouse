//go:build integration

package engine_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/server"
)

// graphFS builds module g from files folder/name → SQL; @on is ON CLUSTER in cluster
// topology, @cluster the cluster of Distributed tables.
func graphFS(env chtest.Env, files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for p, sql := range files {
		out["g/schema/"+p] = file(env.SQL(sql))
	}

	return out
}

// refresh runs schema refresh of module g in a new scratch database.
func refresh(t *testing.T, env chtest.Env, fsys fstest.MapFS, opts ...engine.Option) (*engine.Dump, error) {
	t.Helper()

	return one(testEngine(t, env, chtest.Database(t, env), fsys, opts...).RefreshSchemas(t.Context(), engine.Modules("g")))
}

// problems returns the problems of a GraphError as "object: text".
func problems(t *testing.T, err error) []string {
	t.Helper()
	var ge *engine.GraphError
	if !errors.As(err, &ge) {
		t.Fatalf("want GraphError, got %v", err)
	}
	out := make([]string, 0, len(ge.Problems))
	for _, p := range ge.Problems {
		out = append(out, p.String())
	}

	return out
}

func wantProblem(t *testing.T, got []string, object, text string) {
	t.Helper()
	for _, p := range got {
		if strings.HasPrefix(p, object+": ") && strings.Contains(p, text) {
			return
		}
	}
	t.Errorf("no problem of %s containing %q in\n%s", object, text, strings.Join(got, "\n"))
}

// References the graph cannot see are refused at their line, on every version; declared
// opaque, the objects are initiators.
func TestGraphRefusesUnseenReferences(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	fsys := graphFS(env, map[string]string{
		"01_table/t.sql": "CREATE TABLE IF NOT EXISTS t@on (k UInt64, v String) ENGINE = MergeTree ORDER BY k",
		"01_table/t_merge.sql": "CREATE TABLE IF NOT EXISTS t_merge@on (k UInt64, v String) " +
			"ENGINE = Merge(currentDatabase(), '^t$')",
		"02_dict/d_a.sql": "CREATE DICTIONARY IF NOT EXISTS d_a@on (k UInt64, v String) PRIMARY KEY k " +
			"SOURCE(CLICKHOUSE(DB '${CH_DB}' TABLE 't' USER 'default' PASSWORD '${CH_PASSWORD}')) " +
			"LIFETIME(0) LAYOUT(HASHED())",
		"03_view/v_dict.sql": "CREATE OR REPLACE VIEW v_dict@on AS\nSELECT\n    k,\n" +
			"    dictGet(concat('d_', 'a'), 'v', k) AS v\nFROM t",
		"03_view/v_remote.sql": "CREATE OR REPLACE VIEW v_remote@on AS SELECT k FROM " +
			"cluster('@cluster', currentDatabase(), 't')",
	})
	_, err := refresh(t, env, fsys)
	got := problems(t, err)
	wantProblem(t, got, "g/schema/03_view/v_dict.sql:4: v_dict", "dictGet() with a computed name")
	wantProblem(t, got, "g/schema/03_view/v_remote.sql:1: v_remote", "table function cluster()")
	wantProblem(t, got, "g/schema/01_table/t_merge.sql:1: t_merge", "Merge engine")
	if len(got) != 3 {
		t.Errorf("%d problems, want 3:\n%s", len(got), strings.Join(got, "\n"))
	}

	fsys["g/module.yaml"] = file("objects:\n  v_dict: {opaque: true}\n  v_remote: {opaque: true}\n  t_merge: {opaque: true}\n")
	d, err := refresh(t, env, fsys)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []string{"v_dict", "v_remote", "t_merge"} {
		if c := d.Lock.Objects[o].Class; c != "initiator" {
			t.Errorf("%s: class %q, want initiator", o, c)
		}
	}
}

// R2 where order cannot help: an MV on a refreshable view without TO and EMPTY fails
// refresh with advice; with EMPTY it passes; an MV on an MV without TO is a warning.
func TestGraphCycles(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() {
		t.Skip("an RMV without TO lives on one replica; the graph check does not depend on the topology")
	}
	files := map[string]string{
		"01_table/t.sql":  "CREATE TABLE IF NOT EXISTS t (k UInt64) ENGINE = MergeTree ORDER BY k",
		"01_table/t2.sql": "CREATE TABLE IF NOT EXISTS t2 (k UInt64) ENGINE = MergeTree ORDER BY k",
		"05_rmv/r.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR " +
			"ENGINE = MergeTree ORDER BY k AS SELECT k FROM t",
		"07_source_mv/m.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS m TO t2 AS SELECT k FROM r",
	}
	_, err := refresh(t, env, graphFS(env, files))
	got := problems(t, err)
	wantProblem(t, got, "g/schema/07_source_mv/m.sql: m", "fires on refreshable materialized view r")
	wantProblem(t, got, "g/schema/07_source_mv/m.sql: m", "create r with EMPTY")

	empty := maps.Clone(files)
	empty["05_rmv/r.sql"] = "CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR " +
		"ENGINE = MergeTree ORDER BY k EMPTY AS SELECT k FROM t"
	empty["04_mv/inner.sql"] = "CREATE MATERIALIZED VIEW IF NOT EXISTS inner ENGINE = MergeTree ORDER BY k " +
		"AS SELECT k FROM t"
	empty["07_source_mv/m2.sql"] = "CREATE MATERIALIZED VIEW IF NOT EXISTS m2 TO t2 AS SELECT k FROM inner"
	var log bytes.Buffer
	d, err := refresh(t, env, graphFS(env, empty), engine.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "fires on materialized view inner (without TO)") {
		t.Errorf("no warning for m2:\n%s", log.String())
	}
	for o, want := range map[string]string{"r": "initiator", "m": "initiator", "inner": "trigger", "m2": "trigger"} {
		if c := d.Lock.Objects[o].Class; c != want {
			t.Errorf("%s: class %q, want %s", o, c, want)
		}
	}
}

// A dictionary whose source does not load and an RMV whose query fails make refresh
// fail with the server's error.
func TestGraphProbesFailures(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	_, err := refresh(t, env, graphFS(env, map[string]string{
		"01_table/t.sql":     "CREATE TABLE IF NOT EXISTS t@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"01_table/t_out.sql": "CREATE TABLE IF NOT EXISTS t_out@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"02_dict/d.sql": "CREATE DICTIONARY IF NOT EXISTS d@on (k UInt64, v String) PRIMARY KEY k " +
			"SOURCE(CLICKHOUSE(DB '${CH_DB}' USER 'default' PASSWORD '${CH_PASSWORD}' " +
			"QUERY 'SELECT k, nope AS v FROM ${CH_DB}.t')) LIFETIME(0) LAYOUT(HASHED())",
		"05_rmv/r.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR TO t_out " +
			"AS SELECT toUInt64(throwIf(count() = 0, 'no rows')) AS k FROM t",
	}))
	if chtest.EagerDictionaries(t, env) {
		wantCreateError(t, err, "g/schema/02_dict/d.sql", "nope")

		return
	}
	got := problems(t, err)
	wantProblem(t, got, "g/schema/02_dict/d.sql: d", "the dictionary does not load")
	wantProblem(t, got, "g/schema/02_dict/d.sql: d", "nope")
	wantProblem(t, got, "g/schema/05_rmv/r.sql: r", "the first refresh fails")
	wantProblem(t, got, "g/schema/05_rmv/r.sql: r", "no rows")
}

// The lock records every reference with its kind and the class of every object: a
// view over a view, a dictionary over a view, a JOIN in an MV, an MV on a Null table,
// writes through Buffer and Distributed; the data-flow probe confirms the triggers.
func TestGraphEdgesAndClasses(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	d, err := refresh(t, env, graphFS(env, map[string]string{
		"01_table/t.sql":     "CREATE TABLE IF NOT EXISTS t@on (k UInt64, v String) ENGINE = MergeTree ORDER BY k",
		"01_table/t_j.sql":   "CREATE TABLE IF NOT EXISTS t_j@on (k UInt64, n String) ENGINE = MergeTree ORDER BY k",
		"01_table/dst.sql":   "CREATE TABLE IF NOT EXISTS dst@on (k UInt64, n String) ENGINE = MergeTree ORDER BY k",
		"01_table/nul.sql":   "CREATE TABLE IF NOT EXISTS nul@on (k UInt64, v String) ENGINE = Null",
		"01_table/t_buf.sql": "CREATE TABLE IF NOT EXISTS t_buf@on AS t ENGINE = Buffer(currentDatabase(), t, 1, 100, 100, 1000000, 1000000, 100000000, 100000000)",
		"01_table/t_dist.sql": "CREATE TABLE IF NOT EXISTS t_dist@on AS t " +
			"ENGINE = Distributed('@cluster', currentDatabase(), t)",
		"03_view/v1.sql":     "CREATE OR REPLACE VIEW v1@on AS SELECT k, v FROM t",
		"01_table/t_set.sql": "CREATE TABLE IF NOT EXISTS t_set@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"03_view/v2.sql":     "CREATE OR REPLACE VIEW v2@on AS SELECT k FROM v1 WHERE k IN t_set",
		"02_dict/dv.sql": "CREATE DICTIONARY IF NOT EXISTS dv@on (k UInt64, v String) PRIMARY KEY k " +
			"SOURCE(CLICKHOUSE(DB '${CH_DB}' TABLE 'v1' USER 'default' PASSWORD '${CH_PASSWORD}')) " +
			"LIFETIME(0) LAYOUT(HASHED())",
		"04_mv/mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv@on TO dst AS " +
			"SELECT t.k AS k, t_j.n AS n FROM t LEFT JOIN t_j ON t.k = t_j.k",
		"04_mv/mv_nul.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv_nul@on TO t AS SELECT k, v FROM nul",
		// A producer: the probe must not insert into out (the broker does not exist, an
		// insert would hang until the timeout; a real one would get the row).
		"01_table/out.sql": "CREATE TABLE IF NOT EXISTS out@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"08_sink/out_queue.sql": "CREATE TABLE IF NOT EXISTS out_queue@on (k UInt64) ENGINE = Kafka " +
			"SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'out', kafka_group_name = 'g', " +
			"kafka_format = 'JSONEachRow'",
		"09_sink_mv/out_mv.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS out_mv@on TO out_queue AS SELECT k FROM out",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for o, want := range map[string]string{
		"v2":     "map[t_set:ref v1:ref]",
		"dv":     "map[v1:source]",
		"mv":     "map[dst:to t:fires_on t_j:ref]",
		"mv_nul": "map[nul:fires_on t:to]",
		"t_buf":  "map[t:engine]",
		"t_dist": "map[t:engine]",
	} {
		if got := fmtMap(d.Lock.Objects[o].After); got != want {
			t.Errorf("%s: after %s, want %s", o, got, want)
		}
	}
	for o, want := range map[string]string{
		"t": "passive", "nul": "passive", "t_buf": "passive", "t_dist": "passive", "v2": "passive", "dv": "passive",
		"mv": "trigger", "mv_nul": "trigger", "out_mv": "trigger",
	} {
		if c := d.Lock.Objects[o].Class; c != want {
			t.Errorf("%s: class %q, want %s", o, c, want)
		}
	}
}

// wantCreateError: on a server that loads dictionaries at CREATE, a dictionary whose
// source does not load fails the install at its file with the server's error.
func wantCreateError(t *testing.T, err error, file, text string) {
	t.Helper()
	var ge *engine.GraphError
	if err == nil || errors.As(err, &ge) || !strings.Contains(err.Error(), file+": ") ||
		!strings.Contains(err.Error(), text) {
		t.Fatalf("want the install to fail at %s with %q, got %v", file, text, err)
	}
}

func fmtMap(m map[string]string) string {
	var b strings.Builder
	b.WriteString("map[")
	for i, k := range slices.Sorted(maps.Keys(m)) {
		if i > 0 {
			b.WriteString(" ")
		}
		b.WriteString(k + ":" + m[k])
	}

	return b.String() + "]"
}

// References to other databases are recorded as db.name; before a bootstrap they must
// exist.
func TestGraphExternalReferences(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	fsys := graphFS(env, map[string]string{
		"03_view/v.sql": "CREATE OR REPLACE VIEW v@on AS SELECT dummy FROM system.one",
	})
	d, err := refresh(t, env, fsys)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmtMap(d.Lock.Objects["v"].After); got != "map[system.one:ref]" {
		t.Fatalf("after %s", got)
	}
	lock := d.Lock.Objects["v"]
	lock.After = map[string]string{"system.one": "ref", "nodb.t": "ref"}
	d.Lock.Objects["v"] = lock
	fsys["g/schema.lock"] = &fstest.MapFile{Data: d.Lock.Marshal()}
	_, err = testEngine(t, env, chtest.Database(t, env), fsys).Install(t.Context())
	var pe *engine.PreflightError
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "nodb.t, referenced by g/v, does not exist") ||
		strings.Contains(err.Error(), "system.one") {
		t.Fatalf("want a preflight error for nodb.t only, got %v", err)
	}
}

// An RMV calling a parameterised view by its bare name: at CREATE the server qualifies
// table names but not the call, and the refresh resolves it against the default database
// on 25.5 (fails), in the RMV's database on 26.8. schema refresh must agree with the
// server on every version, and 25.5 must fail (SERVER_FACTS, addendum "facts behind the
// H3 graph").
func TestGraphBareParameterisedViewInRMV(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	files := map[string]string{
		"01_table/t.sql":   "CREATE TABLE IF NOT EXISTS t@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"01_table/out.sql": "CREATE TABLE IF NOT EXISTS out@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"03_view/pv.sql":   "CREATE OR REPLACE VIEW pv@on AS SELECT k FROM t WHERE k < {n:UInt64}",
		"05_rmv/r.sql":     "CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR TO out AS SELECT k FROM pv(n = 10)",
	}

	// What the server does: the same objects created by plain SQL in their database.
	db := chtest.Database(t, env)
	for _, f := range []string{"01_table/t.sql", "01_table/out.sql", "03_view/pv.sql", "05_rmv/r.sql"} {
		if _, err := db.ExecContext(ctx, string(graphFS(env, map[string]string{f: files[f]})["g/schema/"+f].Data)); err != nil {
			t.Fatal(err)
		}
	}
	_, waitErr := db.ExecContext(ctx, "SYSTEM WAIT VIEW `"+dbName(t, db)+"`.r")
	serverFails := waitErr != nil
	var version string
	if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	reason := ""
	if waitErr != nil {
		reason, _, _ = strings.Cut(waitErr.Error(), ", Stack trace")
	}
	t.Logf("ClickHouse %s: refresh of a bare parameterised-view call fails: %v %s", version, serverFails, reason)
	if strings.HasPrefix(version, "25.5.") && !serverFails {
		t.Error("25.5 refreshed a bare parameterised-view call; SERVER_FACTS says it fails")
	}

	// The dump keeps the database of the call (25.5 prints `db`.pv(, 25.8+ `db.pv`().
	qualified := maps.Clone(files)
	qualified["05_rmv/r.sql"] = "CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR TO out " +
		"AS SELECT k FROM ${CH_DB}.pv(n = 10)"
	d, err := refresh(t, env, graphFS(env, qualified))
	if err != nil {
		t.Fatalf("qualified call: %v", err)
	}
	i := slices.IndexFunc(d.Files, func(f engine.DumpFile) bool { return f.Path == "05_rmv/r.sql" })
	if i < 0 {
		t.Fatalf("no 05_rmv/r.sql in the dump")
	}
	if c := string(d.Files[i].Content); !strings.Contains(c, "${CH_DB}.pv`(") && !strings.Contains(c, "${CH_DB}.pv(") {
		t.Errorf("the dump drops the database of the call:\n%s", c)
	}
	// The lock entry does not depend on the database (the scratch one of the refresh), nor
	// on the release: the argument is hidden (TestGraphHiddenViewArgs).
	if l := d.Lock.Objects["r"].DDL; !strings.Contains(l, "FROM pv(n = '[HIDDEN]')") {
		t.Errorf("schema.lock entry of r:\n%s", l)
	}

	_, err = refresh(t, env, graphFS(env, files))
	if !serverFails {
		if err != nil {
			t.Fatalf("the server refreshes it, refresh fails: %v", err)
		}

		return
	}
	got := problems(t, err)
	wantProblem(t, got, "g/schema/05_rmv/r.sql: r", "the first refresh fails")
	wantProblem(t, got, "g/schema/05_rmv/r.sql: r", "pv")
}

// 26.11+ shows the arguments of a call of a parameterised view as '[HIDDEN]', a
// parameter passed on by a view too (docs/research/SERVER_FACTS.md, "Arguments of
// parameterised views hidden"). On every release: schema refresh probes what the views
// read with default values of the types of the parameters, skips a view whose SELECT
// fails with them (a division by a parameter), and writes the arguments hidden
// in schema.lock, so a changed argument leaves no stale value there and install agrees
// with the lock. The calls are qualified: ON CLUSTER does not qualify a call of a view
// (TestGraphBareParameterisedViewInRMV).
func TestGraphHiddenViewArgs(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	files := func(n string) map[string]string {
		return map[string]string{
			"01_table/t.sql":   "CREATE TABLE IF NOT EXISTS t@on (k UInt64, d Date) ENGINE = MergeTree ORDER BY k",
			"01_table/out.sql": "CREATE TABLE IF NOT EXISTS out@on (k UInt64) ENGINE = MergeTree ORDER BY k",
			"03_view/pv.sql":   "CREATE OR REPLACE VIEW pv@on AS SELECT k FROM t WHERE k < {n:UInt64} AND d >= {since:Date}",
			"03_view/pz.sql":   "CREATE OR REPLACE VIEW pz@on AS SELECT k FROM t WHERE k > intDiv(10, {n:UInt64})",
			"04_view/p2.sql":   "CREATE OR REPLACE VIEW p2@on AS SELECT k FROM ${CH_DB}.pv(n = {m:UInt64}, since = '2026-01-01')",
			"04_view/c.sql":    "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = " + n + ", since = '2026-01-01')",
			"05_mv/m.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS m@on TO out AS " +
				"SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.pv(n = " + n + ", since = '2026-01-01'))",
			"05_mv/mz.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mz@on TO out AS " +
				"SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.pz(n = 5))",
		}
	}
	fsys := graphFS(env, files("10"))
	d, err := refresh(t, env, fsys)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	for _, name := range []string{"c", "m"} {
		l := d.Lock.Objects[name]
		if !strings.Contains(l.DDL, "pv(n = '[HIDDEN]', since = '[HIDDEN]')") {
			t.Errorf("schema.lock entry of %s shows the arguments:\n%s", name, l.DDL)
		}
	}
	if u := d.Lock.Objects["m"].Unconfirmed; len(u) > 0 {
		t.Errorf("the reads of m are not confirmed: %v", u)
	}

	// An argument changed after the lock was written: the lock is the same, the file
	// is the new one, and install agrees with the lock.
	fsys = graphFS(env, files("20"))
	fsys["g/schema.lock"] = &fstest.MapFile{Data: d.Lock.Marshal()}
	d2, err := refresh(t, env, fsys)
	if err != nil {
		t.Fatalf("refresh of a changed argument: %v", err)
	}
	if a, b := d.Lock.Objects["m"].DDL, d2.Lock.Objects["m"].DDL; a != b {
		t.Errorf("schema.lock entry of m changed:\n%s\n%s", a, b)
	}
	i := slices.IndexFunc(d2.Files, func(f engine.DumpFile) bool { return f.Path == "05_mv/m.sql" })
	if i < 0 || !strings.Contains(string(d2.Files[i].Content), "n = 20") {
		t.Fatalf("the file of m is not the changed one")
	}
	fsys["g/schema.lock"] = &fstest.MapFile{Data: d2.Lock.Marshal()}
	e := testEngine(t, env, chtest.Database(t, env), fsys)
	if _, err := e.Install(ctx); err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := e.CheckSchemaLock(ctx); err != nil {
		t.Fatalf("the live database does not agree with schema.lock: %v", err)
	}
}

// The QUERY of a CLICKHOUSE dictionary source runs in the default database of the source
// user, not in DB: an unqualified table does not load (here the user's default is
// "default"), a qualified one does.
func TestGraphUnqualifiedDictionaryQuery(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	dict := func(from string) map[string]string {
		return map[string]string{
			"01_table/t.sql": "CREATE TABLE IF NOT EXISTS t@on (k UInt64, v String) ENGINE = MergeTree ORDER BY k",
			"02_dict/d.sql": "CREATE DICTIONARY IF NOT EXISTS d@on (k UInt64, v String) PRIMARY KEY k " +
				"SOURCE(CLICKHOUSE(DB '${CH_DB}' USER 'default' PASSWORD '${CH_PASSWORD}' " +
				"QUERY 'SELECT k, v FROM " + from + "')) LIFETIME(0) LAYOUT(HASHED())",
		}
	}
	_, err := refresh(t, env, graphFS(env, dict("t")))
	if chtest.EagerDictionaries(t, env) {
		wantCreateError(t, err, "g/schema/02_dict/d.sql", "t")

		return
	}
	got := problems(t, err)
	wantProblem(t, got, "g/schema/02_dict/d.sql: d", "the dictionary does not load")
	if _, err := refresh(t, env, graphFS(env, dict("${CH_DB}.t"))); err != nil {
		t.Fatalf("qualified QUERY: %v", err)
	}
}

// A CREATE of a kind modhouse does not model (here LIVE VIEW, experimental and gone in
// 26.10) is an object of kind other: refresh records it, an initiator, and install
// creates it in the tail (docs/DESIGN.md, "Unknown object kinds").
func TestUnknownCreateKind(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := context.Background()
	open := func() *sql.DB {
		dbEnv, _ := chtest.NewDatabase(t, env)
		db, err := sql.Open("clickhouse", dbEnv.DSN+"?allow_experimental_live_view=1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })

		return db
	}
	db := open()
	if _, err := db.ExecContext(ctx, "CREATE LIVE VIEW probe AS SELECT 1"); err != nil {
		t.Skipf("the server has no LIVE VIEW: %v", err)
	}
	if _, err := db.ExecContext(ctx, "DROP TABLE probe SYNC"); err != nil {
		t.Fatal(err)
	}
	fsys := graphFS(env, map[string]string{
		"t.sql":  "CREATE TABLE IF NOT EXISTS t@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"lv.sql": "CREATE LIVE VIEW IF NOT EXISTS lv@on AS SELECT count() AS n FROM t",
	})
	d, err := one(testEngine(t, env, db, fsys, engine.WithScratch(func(context.Context) (*sql.DB, func() error, error) {
		return open(), func() error { return nil }, nil
	})).RefreshSchemas(ctx, engine.Modules("g")))
	if err != nil {
		t.Fatal(err)
	}
	if lo := d.Lock.Objects["lv"]; lo.Kind != "other" || lo.Class != "initiator" || lo.File != "lv.sql" ||
		fmtMap(lo.After) != "map[t:ref]" {
		t.Fatalf("lv: %+v", lo)
	}

	target := open()
	eng := testEngine(t, env, target, withDump(fsys, d))
	p, err := eng.Plan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Tail.Objects) != 1 || p.Tail.Objects[0].Object != "lv" {
		t.Fatalf("tail %+v", p.Tail.Objects)
	}
	if _, err := eng.Install(ctx); err != nil {
		t.Fatal(err)
	}
	var engine string
	if err := target.QueryRowContext(ctx, "SELECT engine FROM system.tables WHERE database = currentDatabase() "+
		"AND name = 'lv'").Scan(&engine); err != nil || engine != "LiveView" {
		t.Fatalf("lv: %q %v", engine, err)
	}
	if _, err := eng.Install(ctx); err != nil {
		t.Fatalf("second install: %v", err)
	}
}

// A schema file that creates something system.tables does not list (a function, a
// global object) fails refresh instead of leaving schema.lock without it.
func TestRefreshRefusesNonDatabaseObject(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	name := "f_" + strings.TrimPrefix(dbName(t, chtest.Database(t, env)), "test_")
	fsys := graphFS(env, map[string]string{
		"t.sql":       "CREATE TABLE IF NOT EXISTS t@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		name + ".sql": "CREATE FUNCTION IF NOT EXISTS " + name + "@on AS (x) -> x + 1",
	})
	t.Cleanup(func() {
		_, _ = chtest.Open(t, env).ExecContext(context.Background(), "DROP FUNCTION IF EXISTS "+name+env.OnCluster())
	})
	_, err := refresh(t, env, fsys)
	wantProblem(t, problems(t, err), "g/schema/"+name+".sql: "+name, "system.tables does not list it")
}

// TestDistributedOnShards: modhouse does not get in the way of Distributed tables
// (docs/ROADMAP.md, M0). The probes never write through a Distributed table into
// another database (it is not probed, and that is no finding); on several shards a view
// behind a Distributed table may fire on another server, so the probe does not expect
// it there: with the key id + 1 the probe row of id 0 goes to the second shard.
func TestDistributedOnShards(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	other := chtest.Database(t, env)
	otherName := dbName(t, other)
	if _, err := other.ExecContext(t.Context(), env.SQL("CREATE TABLE t@on (id UInt64) ENGINE = MergeTree ORDER BY id")); err != nil {
		t.Fatal(err)
	}
	d, err := refresh(t, env, graphFS(env, map[string]string{
		"t_local.sql": "CREATE TABLE IF NOT EXISTS t_local@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"agg.sql":     "CREATE TABLE IF NOT EXISTS agg@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"t.sql": "CREATE TABLE IF NOT EXISTS t@on AS t_local " +
			"ENGINE = Distributed('@cluster', currentDatabase(), t_local, id + 1)",
		"mv_agg.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS mv_agg@on TO agg AS SELECT id FROM t_local",
		"far.sql": "CREATE TABLE IF NOT EXISTS far@on (id UInt64) " +
			"ENGINE = Distributed('@cluster', '" + otherName + "', t, rand())",
	}))
	if err != nil {
		t.Fatalf("schema refresh on %d shard(s): %v", env.Shards, err)
	}
	if c := d.Lock.Objects["mv_agg"].Class; c != "trigger" {
		t.Errorf("mv_agg: class %q", c)
	}
	from := "t"
	if env.IsCluster() {
		from = "clusterAllReplicas('" + env.Cluster + "', currentDatabase(), t)"
	}
	if n := chtest.Scalar[uint64](t, other, "SELECT count() FROM "+from); n != 0 {
		t.Fatalf("the probe wrote %d row(s) into %s.t", n, otherName)
	}
}

// A change of an argument of a call of a parameterised view, which the lock does not
// keep (TestGraphHiddenViewArgs): schema refresh takes the object from the migration
// that changed it, with its placeholder, not from the old file, and the installed view
// reads with the new value; an unchanged object keeps its file; the arguments are not
// compared on any release, as a hidden password (canonical DDL hides them): diff sees
// two values as the same, but refresh rejects an unprovable hand edit; an MV ALTERed
// by MODIFY QUERY, dumped from the server, is refused where the server hides an
// argument, of a String parameter too: the file would pass '[HIDDEN]', which a String
// takes as a value.
func TestRefreshViewArgChanged(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	fsys := graphFS(env, map[string]string{
		"01_table/t.sql":   "CREATE TABLE IF NOT EXISTS t@on (k UInt64, s String) ENGINE = MergeTree ORDER BY k",
		"03_view/pv.sql":   "CREATE OR REPLACE VIEW pv@on AS SELECT k FROM t WHERE k < {n:UInt64}",
		"03_view/ps.sql":   "CREATE OR REPLACE VIEW ps@on AS SELECT k FROM t WHERE s = {s:String}",
		"01_table/out.sql": "CREATE TABLE IF NOT EXISTS out@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"04_view/c.sql":    "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 10)",
		"05_mv/m.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS m@on TO out AS " +
			"SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.pv(n = 10))",
		"05_mv/ms.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS ms@on TO out AS " +
			"SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.ps(s = 'x'))",
	})
	fsys["g/migrations/20260101000000_init.sql"] = file("SELECT 1")
	d, err := refresh(t, env, fsys)
	if err != nil {
		t.Fatal(err)
	}
	base := withDump(fsys, d)
	db := chtest.Database(t, env)
	vars := engine.WithVars(engine.Vars{"CH_DB": dbName(t, db), "CH_PASSWORD": "modhouse", "LIMIT": "10"})
	run := func(head fstest.MapFS) (*engine.Dump, error) {
		return one(testEngine(t, env, chtest.Database(t, env), head, vars).RefreshSchemas(t.Context(),
			engine.BaseFS(base), engine.Modules("g")))
	}
	fileOf := func(d *engine.Dump, path string) engine.DumpFile {
		t.Helper()
		i := slices.IndexFunc(d.Files, func(f engine.DumpFile) bool { return f.Path == path })
		if i < 0 {
			t.Fatalf("no file %s: %+v", path, d.Files)
		}

		return d.Files[i]
	}
	hides := !server.Older(chtest.Scalar[string](t, db, "SELECT version()"), "26.11")

	// Nothing changed: the files are kept as they are.
	head := maps.Clone(base)
	head["g/migrations/20260102000000_noop.sql"] = file("SELECT 2")
	d1, err := run(head)
	if err != nil {
		t.Fatalf("nothing changed: %v", err)
	}
	if f := fileOf(d1, "04_view/c.sql"); !f.Verbatim || !bytes.Equal(f.Content, base["g/schema/04_view/c.sql"].Data) {
		t.Errorf("an unchanged object does not keep its file: %+v", f)
	}

	// A migration creates the view again with another argument: the file and the view
	// installed from it take it.
	head = maps.Clone(base)
	head["g/migrations/20260102000000_arg.sql"] = file(env.SQL(
		"CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 20)"))
	d2, err := run(head)
	if err != nil {
		t.Fatalf("an argument changed by a migration: %v", err)
	}
	if f := fileOf(d2, "04_view/c.sql"); f.Verbatim || !strings.Contains(string(f.Content), "n = 20") {
		t.Errorf("the file of c does not take the argument of the migration: %s", f.Content)
	}
	if l := d2.Lock.Objects["c"].DDL; !strings.Contains(l, "pv(n = '[HIDDEN]')") {
		t.Errorf("schema.lock entry of c:\n%s", l)
	}
	installed := chtest.Database(t, env)
	if _, err := testEngine(t, env, installed, withDump(head, d2)).Install(ctx); err != nil {
		t.Fatal(err)
	}
	execOK(t, installed, "INSERT INTO t (k) SELECT number FROM numbers(30)")
	if n := chtest.Scalar[uint64](t, installed, "SELECT count() FROM c"); n != 20 {
		t.Errorf("the installed view reads %d rows, want 20 (n = 20)", n)
	}
	before := chtest.Database(t, env)
	if _, err := testEngine(t, env, before, base).Install(ctx); err != nil {
		t.Fatal(err)
	}
	if rep, err := engine.Diff(ctx, before, installed); err != nil || !rep.OK() {
		t.Errorf("diff of n = 10 and n = 20, the arguments not compared: %+v, %v", rep, err)
	}

	// A placeholder in an argument of a call: the query of a view is no place refresh
	// writes a placeholder back to, refused before anything is installed.
	head = maps.Clone(base)
	head["g/migrations/20260102000000_var.sql"] = file(env.SQL(
		"CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = ${LIMIT})"))
	var ue *engine.UnmodeledError
	if _, err := run(head); !errors.As(err, &ue) || len(ue.Problems) != 1 ||
		!strings.Contains(ue.Problems[0], "${LIMIT} stands where") {
		t.Errorf("a placeholder in the query of a view: %v", err)
	}

	// The argument edited by hand in the schema file, without a migration.
	edited := maps.Clone(base)
	edited["g/schema/04_view/c.sql"] = file(env.SQL("CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 30)"))
	var hiddenEdit *engine.ProvenanceError
	if _, err := run(edited); !errors.As(err, &hiddenEdit) || !strings.Contains(err.Error(), "values hidden by canonical DDL") {
		t.Errorf("hand edit of a hidden argument must be refused: %v", err)
	}
	// Even without the HEAD lock, the source contract must be checked.
	delete(edited, "g/schema.lock")
	if _, err := run(edited); !errors.As(err, &hiddenEdit) {
		t.Errorf("hand edit of a hidden argument without HEAD lock: %v", err)
	}
	cosmetic := maps.Clone(base)
	cosmetic["g/schema/04_view/c.sql"] = file("-- comment\n" + string(base["g/schema/04_view/c.sql"].Data))
	if _, err := run(cosmetic); err != nil {
		t.Errorf("cosmetic edit of a view with a hidden argument: %v", err)
	}

	// The query of an MV changed by ALTER … MODIFY QUERY: dumped from the server.
	for _, tc := range []struct{ mv, query, want string }{
		{"m", "SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.pv(n = 40))", "n = 40"},
		{"ms", "SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.ps(s = 'y'))", "s = 'y'"},
	} {
		altered := maps.Clone(base)
		altered["g/migrations/20260102000000_query.sql"] = file(env.SQL(
			"ALTER TABLE " + tc.mv + "@on MODIFY QUERY " + tc.query))
		d3, err := run(altered)
		var pe *engine.ProvenanceError
		switch {
		case hides && (!errors.As(err, &pe) || !strings.Contains(err.Error(), "hides an argument of a parameterised view")):
			t.Errorf("%s: the server hides the arguments, MODIFY QUERY: %v", tc.mv, err)
		case !hides && err != nil:
			t.Errorf("%s: MODIFY QUERY: %v", tc.mv, err)
		case !hides:
			if f := fileOf(d3, "05_mv/"+tc.mv+".sql"); !strings.Contains(string(f.Content), tc.want) {
				t.Errorf("the file of %s after MODIFY QUERY: %s", tc.mv, f.Content)
			}
		}
	}
}
