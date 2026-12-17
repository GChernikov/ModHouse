//go:build integration

package engine_test

import (
	"bytes"
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// The effective per-query settings must be compatible with lexical history.
func TestRefreshRejectsNoopDDLSettings(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server suffices to check the effective settings")
	}
	fsys := fstest.MapFS{
		"m/schema/t.sql":                       file("CREATE TABLE IF NOT EXISTS t (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	for _, name := range []string{"create_if_not_exists", "ignore_drop_queries_probability"} {
		t.Run(name, func(t *testing.T) {
			db := chtest.Database(t, env)
			topology := engine.Topology{Settings: map[string]string{name: "1"}}
			e := testEngine(t, env, db, fsys, engine.WithTopology(topology))
			_, err := e.RefreshSchemas(t.Context(), engine.Modules("m"))
			var ue *engine.UnmodeledError
			if !errors.As(err, &ue) || !strings.Contains(err.Error(), name+" must be 0") {
				t.Fatalf("expected setting refusal: %v", err)
			}
			if n := chtest.Scalar[uint64](t, db,
				"SELECT count() FROM system.tables WHERE database = currentDatabase()"); n != 0 {
				t.Fatalf("refresh executed DDL before refusing: %d tables", n)
			}
		})
	}
}

// TestRefreshFromHistory (docs/DESIGN.md, "Schema refresh"): the file of a changed object
// is the statement that defined it, with its placeholders (a schema file verbatim, a
// migration statement renamed, EMPTY and comments kept), and its lock entry has the
// placeholders of that statement whatever the values are (empty, equal to a name, a
// number, two variables with one value: by their place); an unchanged object keeps its
// file byte for byte; an object ALTERed after its definition is dumped with the
// placeholders of its history at their places, one where refresh cannot write it back is
// refused. The values are real: a dictionary loads with its password, also on a server
// that loads dictionaries at CREATE.
func TestRefreshFromHistory(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	on := env.OnCluster()
	f := func(s string) *fstest.MapFile { return file(env.SQL(s)) }
	queue := func(name, columns string) string {
		return strings.ReplaceAll("CREATE TABLE IF NOT EXISTS "+name+"@on ("+columns+")\n"+
			"  ENGINE = Kafka SETTINGS kafka_broker_list = '${BROKERS}', kafka_topic_list = '${TOPIC_PREFIX}orders',\n"+
			"    kafka_group_name = '${GROUP_PREFIX}orders', kafka_format = 'JSONEachRow', kafka_num_consumers = ${N}",
			"@on", on)
	}
	dict := func(name string) string {
		return strings.ReplaceAll("CREATE DICTIONARY IF NOT EXISTS "+name+"@on (id UInt64)\nPRIMARY KEY id\n"+
			"SOURCE(CLICKHOUSE(USER 'default' PASSWORD '${CH_PASSWORD}' QUERY 'SELECT id FROM ${CH_DB}.t'))\n"+
			"LIFETIME(0) LAYOUT(FLAT())", "@on", on)
	}
	handwritten := "-- orders from the shop\n" + queue("q", "id UInt64") + "\n"
	fsys := fstest.MapFS{
		"m/schema/kafka/q.sql":                 file(handwritten),
		"m/schema/t.sql":                       f("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/schema/d.sql":                       file(dict("d")),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	newEngine := func(db *sql.DB, fsys fstest.MapFS, prefix string) *engine.Engine {
		opts := []engine.Option{
			engine.WithAppliedBy("test"), scratchDatabases(t, env),
			engine.WithVars(engine.Vars{
				"CH_DB": "unused", "CH_PASSWORD": "modhouse", "BROKERS": "kafka:9092", "N": "1",
				"TOPIC_PREFIX": prefix, "GROUP_PREFIX": prefix,
			}),
			engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
		}
		if env.IsCluster() {
			opts = append(opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
		}
		eng, err := engine.New(db, fsys, opts...)
		if err != nil {
			t.Fatal(err)
		}

		return eng
	}
	content := func(d *engine.Dump, p string) string {
		t.Helper()
		for _, f := range d.Files {
			if f.Path == p {
				return string(f.Content)
			}
		}
		t.Fatalf("%s not dumped: %+v", p, d.Files)

		return ""
	}
	placeholders := []string{
		"kafka_broker_list = '${BROKERS}'", "kafka_topic_list = '${TOPIC_PREFIX}orders'",
		"kafka_group_name = '${GROUP_PREFIX}orders'", "kafka_num_consumers = ${N}",
	}

	// 1. No lock yet, empty prefixes (the topic and the group both 'orders'): every file is
	// its schema file, byte for byte; the lock has the placeholders, each at its place.
	first, err := one(newEngine(chtest.Database(t, env), fsys, "").RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	if first.Lock.Migration != 20260101000000 {
		t.Errorf("the lock records migration %d", first.Lock.Migration)
	}
	for _, df := range first.Files {
		if df.Verbatim || !bytes.Equal(df.Content, fsys["m/schema/"+df.Path].Data) {
			t.Errorf("%s:\n%s", df.Path, df.Content)
		}
	}
	for _, want := range placeholders {
		if !strings.Contains(first.Lock.Objects["q"].DDL, want) {
			t.Errorf("lock entry of q without %s:\n%s", want, first.Lock.Objects["q"].DDL)
		}
	}
	if e := first.Lock.Objects["d"].DDL; !strings.Contains(e, "PASSWORD '[HIDDEN]'") || strings.Contains(e, "unused") {
		t.Errorf("lock entry of d:\n%s", e)
	}

	// 2. With the lock and prefixes equal to a name of the schema: every file and lock
	// entry kept verbatim.
	locked := withDump(fsys, first)
	second, err := one(newEngine(chtest.Database(t, env), locked, "q").RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range second.Files {
		if !f.Verbatim || !bytes.Equal(f.Content, locked["m/schema/"+f.Path].Data) {
			t.Errorf("%s not kept verbatim:\n%s", f.Path, f.Content)
		}
	}
	if !reflect.DeepEqual(second.Lock.Objects, first.Lock.Objects) {
		t.Errorf("lock changed:\n%s\n%s", second.Lock.Marshal(), first.Lock.Marshal())
	}

	// 2a. A column added by hand to a schema file since the base, without a migration:
	// the server still agrees with the lock, so the file would be kept, but it does not create what the
	// migrations give. Refresh fails and says so (exit 2), it does not keep the edit.
	edited := maps.Clone(locked)
	edited["m/schema/t.sql"] = f("CREATE TABLE IF NOT EXISTS t@on (id UInt64, extra UInt8) ENGINE = MergeTree ORDER BY id")
	_, err = one(newEngine(chtest.Database(t, env), edited, "q").RefreshSchemas(ctx, engine.BaseFS(locked),
		engine.Modules("m")))
	var proof *engine.ProofError
	if !errors.As(err, &proof) || !strings.Contains(err.Error(), "m/schema/t.sql does not create what the migrations give") ||
		!errcode.IsFinding(errcode.Code(err)) {
		t.Fatalf("a hand edit: %v", err)
	}

	// Equal prefixes in this scratch environment must not hide a manual
	// replacement of one variable by another. With no base, the current file
	// is the definition and the stale lock must be regenerated instead.
	bindingEdit := maps.Clone(locked)
	bindingEdit["m/schema/kafka/q.sql"] = file(strings.Replace(
		string(locked["m/schema/kafka/q.sql"].Data), "${TOPIC_PREFIX}", "${GROUP_PREFIX}", 1))
	_, err = one(newEngine(chtest.Database(t, env), bindingEdit, "q").RefreshSchemas(ctx,
		engine.BaseFS(locked), engine.Modules("m")))
	var provenanceErr *engine.ProvenanceError
	if !errors.As(err, &provenanceErr) || !strings.Contains(err.Error(), "placeholder bindings without a migration") {
		t.Fatalf("equal-valued binding edit: %v", err)
	}
	// A stale or absent HEAD lock must not bypass the same binding check.
	withoutLock := maps.Clone(bindingEdit)
	delete(withoutLock, "m/schema.lock")
	_, err = one(newEngine(chtest.Database(t, env), withoutLock, "q").RefreshSchemas(ctx,
		engine.BaseFS(locked), engine.Modules("m")))
	if !errors.As(err, &provenanceErr) || !strings.Contains(err.Error(), "placeholder bindings without a migration") {
		t.Fatalf("equal-valued binding edit without HEAD lock: %v", err)
	}
	rebound, err := one(newEngine(chtest.Database(t, env), bindingEdit, "q").
		RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rebound.Lock.Objects["q"].DDL, "kafka_topic_list = '${GROUP_PREFIX}orders'") {
		t.Fatal("old lock kept the wrong placeholder")
	}

	// 3. Migrations recreate q, create q2 and d2 under other names and rename them,
	// create an RMV with EMPTY and ALTER t (no placeholder): q, q2, d2 and r are their
	// statements, t is dumped, d stays verbatim.
	base := maps.Clone(locked)
	head := maps.Clone(locked)
	head["m/migrations/20260102000000_note.sql"] = file("DROP TABLE IF EXISTS q" + on + " SYNC;\n" +
		"-- the note\n" + queue("q", "id UInt64, note String /* why */") + ";\n")
	head["m/migrations/20260103000000_renamed.sql"] = file(queue("q2_tmp", "id UInt64") + ";\n" +
		"RENAME TABLE q2_tmp TO q2" + on + ";\n" + dict("d2_tmp") + ";\nRENAME DICTIONARY d2_tmp TO d2" + on + ";\n")
	head["m/migrations/20260104000000_rmv.sql"] = file("CREATE MATERIALIZED VIEW IF NOT EXISTS r " +
		"REFRESH EVERY 1 HOUR APPEND TO t EMPTY AS SELECT 1 AS id")
	head["m/migrations/20260105000000_alter.sql"] = f("ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8")
	third, err := one(newEngine(chtest.Database(t, env), head, "").RefreshSchemas(ctx, engine.BaseFS(base), engine.Modules("m")))
	if verr := (*engine.ValidationError)(nil); errors.As(err, &verr) {
		t.Fatalf("%v: %+v", err, verr.Violations)
	}
	if err != nil {
		t.Fatal(err)
	}
	var verbatim []string
	for _, f := range third.Files {
		if f.Verbatim {
			verbatim = append(verbatim, f.Path)
		}
	}
	if want := []string{"d.sql"}; !slices.Equal(verbatim, want) {
		t.Errorf("verbatim %v, want %v", verbatim, want)
	}
	for p, want := range map[string]string{
		"kafka/q.sql": queue("q", "id UInt64, note String /* why */"),
		"q2.sql":      queue("q2", "id UInt64"),
		"d2.sql":      dict("d2"),
		"r.sql":       "CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR APPEND TO t EMPTY AS SELECT 1 AS id",
	} {
		if got := content(third, p); got != want+";\n" {
			t.Errorf("%s:\n%s\nwant\n%s", p, got, want)
		}
	}
	if tt := content(third, "t.sql"); !strings.Contains(tt, "`v` UInt8") || strings.Contains(tt, "ALTER") {
		t.Errorf("t.sql:\n%s", tt)
	}
	for _, name := range []string{"q", "q2"} {
		for _, want := range placeholders {
			if !strings.Contains(third.Lock.Objects[name].DDL, want) {
				t.Errorf("lock entry of %s without %s:\n%s", name, want, third.Lock.Objects[name].DDL)
			}
		}
	}

	// 4. ALTERs of an object whose definition has a placeholder: the file is the DDL of
	// the server, each placeholder put back where its statement wrote it last (a setting
	// of the CREATE, a setting of MODIFY SETTING), in the file and in the lock entry.
	refreshed := withDump(head, third)
	altered := maps.Clone(refreshed)
	altered["m/migrations/20260106000000_c.sql"] = f("CREATE TABLE IF NOT EXISTS c@on (id UInt64) " +
		"ENGINE = MergeTree ORDER BY id SETTINGS min_rows_for_wide_part = ${N};\n" +
		"ALTER TABLE c@on ADD COLUMN IF NOT EXISTS v UInt8;\nALTER TABLE c@on MODIFY SETTING min_bytes_for_wide_part = ${N}")
	fourth, err := one(newEngine(chtest.Database(t, env), altered, "").RefreshSchemas(ctx, engine.BaseFS(refreshed),
		engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	cFile := content(fourth, "c.sql")
	for _, want := range []string{"min_rows_for_wide_part = ${N}", "min_bytes_for_wide_part = ${N}", "`v` UInt8"} {
		if !strings.Contains(cFile, want) || !strings.Contains(fourth.Lock.Objects["c"].DDL, want) {
			t.Errorf("c without %s:\n%s\n%s", want, cFile, fourth.Lock.Objects["c"].DDL)
		}
	}

	// 4b. A placeholder where refresh cannot write it back by its place (a default, a
	// comment): refused before anything is installed, at its line; lint finds it first.
	misplaced := maps.Clone(refreshed)
	misplaced["m/migrations/20260106000000_c.sql"] = f("CREATE TABLE IF NOT EXISTS c@on (id UInt64, " +
		"s String DEFAULT '${TOPIC_PREFIX}d') ENGINE = MergeTree ORDER BY id;\n" +
		"ALTER TABLE c@on MODIFY COMMENT '${GROUP_PREFIX}note'")
	_, err = one(newEngine(chtest.Database(t, env), misplaced, "").RefreshSchemas(ctx, engine.BaseFS(refreshed),
		engine.Modules("m")))
	var ue *engine.UnmodeledError
	if !errors.As(err, &ue) || len(ue.Problems) != 2 ||
		!strings.HasPrefix(ue.Problems[0], "m/migrations/20260106000000_c.sql:1: ${TOPIC_PREFIX} stands where") ||
		!strings.HasPrefix(ue.Problems[1], "m/migrations/20260106000000_c.sql:2: ${GROUP_PREFIX} stands where") {
		t.Fatalf("want an UnmodeledError of two placeholders, got %v", err)
	}
	// 4c. A statement on an object of another database: the history follows names, it
	// would take the change for one of c; refused before anything is installed.
	foreign := maps.Clone(refreshed)
	foreign["m/migrations/20260106000000_c.sql"] = f("ALTER TABLE elsewhere.c MODIFY SETTING min_bytes_for_wide_part = ${N}")
	_, err = one(newEngine(chtest.Database(t, env), foreign, "").RefreshSchemas(ctx, engine.BaseFS(refreshed),
		engine.Modules("m")))
	if !errors.As(err, &ue) || len(ue.Problems) != 1 || !strings.Contains(ue.Problems[0], "elsewhere.c, of another database") {
		t.Fatalf("want an UnmodeledError of another database, got %v", err)
	}
	rep, err := newEngine(nil, misplaced, "").Lint(ctx, engine.BaseFS(refreshed))
	if err != nil {
		t.Fatal(err)
	}
	if n := slices.IndexFunc(rep.Violations, func(v engine.Violation) bool {
		return v.Rule == "placeholder_place" && v.Level == engine.LevelError
	}); n < 0 {
		t.Errorf("lint: %+v", rep.Violations)
	}

	// 5. A placeholder in the TTL (code: INTERVAL ${N} DAY) of an object changed by
	// ALTER: the TTL is one place, the file and the lock entry retain its author spelling.
	ttl := maps.Clone(refreshed)
	ttl["m/migrations/20260106000000_c.sql"] = f("SELECT 1;\nCREATE TABLE IF NOT EXISTS c@on (id UInt64, " +
		"d Date) ENGINE = MergeTree ORDER BY id TTL d + INTERVAL ${N} DAY;\nALTER TABLE c@on ADD COLUMN IF NOT EXISTS v UInt8")
	fifth, err := one(newEngine(chtest.Database(t, env), ttl, "").RefreshSchemas(ctx, engine.BaseFS(refreshed),
		engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	if c := content(fifth, "c.sql"); !strings.Contains(c, "INTERVAL ${N} DAY") || !strings.Contains(c, "`v` UInt8") ||
		!strings.Contains(fifth.Lock.Objects["c"].DDL, "INTERVAL ${N} DAY") {
		t.Errorf("c without the TTL placeholder:\n%s\n%s", c, fifth.Lock.Objects["c"].DDL)
	}
	rep, err = newEngine(nil, ttl, "").Lint(ctx, engine.BaseFS(refreshed))
	if err != nil {
		t.Fatal(err)
	}
	// The error: the refresh the migration did not get; the RENAMEs of the history are
	// warnings (non_idempotent_statement).
	var errs []string
	for _, v := range rep.Violations {
		if v.Level == engine.LevelError {
			errs = append(errs, v.Rule)
		}
	}
	if !slices.Equal(errs, []string{"schema_lock_current"}) {
		t.Errorf("lint: %+v", rep.Violations)
	}
}

// TestRefreshReplicatedArgs: a replicated table changed by ALTER keeps the Keeper
// arguments as its definition wrote them, left out or explicit, whatever
// dump.replicated_args is; dump of a live database with replicated_args "omit" leaves
// out only the arguments equal to the server's defaults. The install passes the
// preflight check of default_replica_path on every replica.
func TestRefreshReplicatedArgs(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("a Replicated*MergeTree without arguments needs ON CLUSTER")
	}
	ctx := t.Context()
	short := "CREATE TABLE IF NOT EXISTS s ON CLUSTER '{cluster}' (id UInt64, v UInt64)\n" +
		"ENGINE = ReplicatedReplacingMergeTree(v) ORDER BY id"
	explicit := "CREATE TABLE IF NOT EXISTS x ON CLUSTER '{cluster}' (id UInt64)\n" +
		"ENGINE = ReplicatedMergeTree('/clickhouse/{cluster}/tables/{uuid}/{shard}', '{replica}') ORDER BY id"
	base := fstest.MapFS{
		"m/schema/s.sql":                       file(short + ";\n"),
		"m/schema/x.sql":                       file(explicit + ";\n"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	newEngine := func(db *sql.DB, fsys fstest.MapFS, args string) *engine.Engine {
		eng, err := engine.New(db, fsys, engine.WithAppliedBy("test"), scratchDatabases(t, env),
			engine.WithDump(engine.DumpConfig{ReplicatedArgs: args}),
			engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
		if err != nil {
			t.Fatal(err)
		}

		return eng
	}
	content := func(d *engine.Dump, p string) string {
		t.Helper()
		for _, f := range d.Files {
			if f.Path == p {
				return string(f.Content)
			}
		}
		t.Fatalf("%s not dumped: %+v", p, d.Files)

		return ""
	}

	first, err := one(newEngine(chtest.Database(t, env), base, "").RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	locked := withDump(base, first)
	head := maps.Clone(locked)
	head["m/migrations/20260102000000_alter.sql"] = file(
		"ALTER TABLE s ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS w UInt8;\n" +
			"ALTER TABLE x ON CLUSTER '{cluster}' ADD COLUMN IF NOT EXISTS w UInt8;\n")
	second, err := one(newEngine(chtest.Database(t, env), head, "'/t/{uuid}', '{replica}'").
		RefreshSchemas(ctx, engine.BaseFS(locked), engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"s.sql": "ENGINE = ReplicatedReplacingMergeTree(v)\n",
		"x.sql": "ENGINE = ReplicatedMergeTree('/clickhouse/{cluster}/tables/{uuid}/{shard}', '{replica}')\n",
	} {
		if got := content(second, p); !strings.Contains(got, want) || !strings.Contains(got, "`w` UInt8") {
			t.Errorf("%s:\n%s\nwant %s", p, got, want)
		}
	}

	db := chtest.Database(t, env)
	if _, err := newEngine(db, head, "").Install(ctx); err != nil {
		t.Fatal(err)
	}
	live, err := newEngine(db, fstest.MapFS{"m/module.yaml": file("")}, "omit").Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"s.sql": "ENGINE = ReplicatedReplacingMergeTree(v)\n",
		"x.sql": "ENGINE = ReplicatedMergeTree('/clickhouse/{cluster}/tables/{uuid}/{shard}', '{replica}')\n",
	} {
		if got := content(live, p); !strings.Contains(got, want) {
			t.Errorf("dump %s:\n%s\nwant %s", p, got, want)
		}
	}
}

// TestRefreshDropRenameReplace (docs/DESIGN.md, "Schema refresh"): a migration that
// drops tables (two in one DROP) removes their files, a RENAME moves a file to the new
// name in the folder of the old one, and a table created again by REPLACE TABLE is taken
// from the server, not from the schema file the base installed. A schema file whose
// object neither the base nor a migration creates is refused with that reason.
func TestRefreshDropRenameReplace(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	on := env.OnCluster()
	table := func(name, columns string) *fstest.MapFile {
		return file("CREATE TABLE IF NOT EXISTS " + name + on + " (" + columns + ") ENGINE = MergeTree ORDER BY id\n")
	}
	fsys := fstest.MapFS{
		"m/schema/tables/a.sql":                table("a", "id UInt64"),
		"m/schema/tables/b.sql":                table("b", "id UInt64"),
		"m/schema/c.sql":                       table("c", "id UInt64"),
		"m/schema/x.sql":                       table("x", "id UInt64"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	refresh := func(fsys, base fstest.MapFS) (*engine.Dump, error) {
		eng := testEngine(t, env, chtest.Database(t, env), fsys) //nolint:contextcheck // lives as long as the test
		var opts []engine.RunOption
		if base != nil {
			opts = append(opts, engine.BaseFS(base))
		}

		return one(eng.RefreshSchemas(ctx, append(opts, engine.Modules("m"))...))
	}
	first, err := refresh(fsys, nil)
	if err != nil {
		t.Fatal(err)
	}
	locked := withDump(fsys, first)

	head := maps.Clone(locked)
	head["m/migrations/20260102000000_change.sql"] = file("DROP TABLE IF EXISTS a, x" + on + " SYNC;\n" +
		"RENAME TABLE b TO b2" + on + ";\n" +
		"REPLACE TABLE c" + on + " (id UInt64, extra String) ENGINE = MergeTree ORDER BY id;\n")
	d, err := refresh(head, locked)
	if err != nil {
		t.Fatal(err)
	}
	paths := make([]string, 0, len(d.Files))
	for _, f := range d.Files {
		paths = append(paths, f.Path)
		if f.Path == "c.sql" && !strings.Contains(string(f.Content), "extra") {
			t.Errorf("c.sql is not the replaced table:\n%s", f.Content)
		}
	}
	if !slices.Equal(paths, []string{"c.sql", "tables/b2.sql"}) {
		t.Errorf("files %v", paths)
	}
	if got := slices.Sorted(maps.Keys(d.Lock.Objects)); !slices.Equal(got, []string{"b2", "c"}) {
		t.Errorf("lock %v", got)
	}

	orphan := maps.Clone(locked)
	orphan["m/schema/n.sql"] = table("n", "id UInt64")
	_, err = refresh(orphan, locked)
	var ge *engine.GraphError
	if !errors.As(err, &ge) || !strings.Contains(err.Error(), "no migration does") {
		t.Fatalf("a file without an object: %v", err)
	}
}

// TestRefreshKeepsWhatTheServerDoesNot (docs/DESIGN.md, "Schema refresh"): an object
// changed by ALTER is dumped from the server, which keeps neither EMPTY of a refreshable
// view nor a query setting in the SETTINGS of a CREATE TABLE; both come from the
// definition. Without the setting the table cannot be created again (code 455), and
// without EMPTY a fresh install refreshes the view at once.
func TestRefreshKeepsWhatTheServerDoesNot(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	on := env.OnCluster()
	fsys := fstest.MapFS{
		"m/schema/t.sql": file("CREATE TABLE IF NOT EXISTS t" + on + " (x UInt8) ENGINE = MergeTree ORDER BY x\n"),
		"m/schema/r.sql": file("CREATE MATERIALIZED VIEW IF NOT EXISTS r REFRESH EVERY 1 HOUR APPEND TO t EMPTY " +
			"AS SELECT 1 AS x\n"),
		"m/schema/lc.sql": file("CREATE TABLE IF NOT EXISTS lc" + on + " (x LowCardinality(UInt8)) ENGINE = MergeTree " +
			"ORDER BY tuple() SETTINGS allow_suspicious_low_cardinality_types = 1\n"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	refresh := func(fsys, base fstest.MapFS) (*engine.Dump, error) {
		eng := testEngine(t, env, chtest.Database(t, env), fsys) //nolint:contextcheck // lives as long as the test
		var opts []engine.RunOption
		if base != nil {
			opts = append(opts, engine.BaseFS(base))
		}

		return one(eng.RefreshSchemas(ctx, append(opts, engine.Modules("m"))...))
	}
	first, err := refresh(fsys, nil)
	if err != nil {
		t.Fatal(err)
	}
	locked := withDump(fsys, first)
	head := maps.Clone(locked)
	head["m/migrations/20260102000000_alter.sql"] = file("ALTER TABLE r MODIFY QUERY SELECT 2 AS x;\n" +
		"ALTER TABLE lc" + on + " ADD COLUMN IF NOT EXISTS y UInt8;\n")
	d, err := refresh(head, locked)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string)
	for _, f := range d.Files {
		files[f.Path] = string(f.Content)
	}
	if r := files["r.sql"]; !strings.Contains(r, "EMPTY") || !strings.Contains(r, "SELECT 2") {
		t.Errorf("r.sql:\n%s", r)
	}
	if lc := files["lc.sql"]; !strings.Contains(lc, "allow_suspicious_low_cardinality_types = 1") ||
		!strings.Contains(lc, "`y` UInt8") {
		t.Errorf("lc.sql:\n%s", lc)
	}
}

// Partial refresh uses the actual fresh-install plan of the selected module and
// its dependencies. A migration-only dependency has no FilePlan, but its
// migrations execute before the dependent module; it must not be dumped or dropped.
func TestRefreshPartialWithDependency(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	for _, migrationOnly := range []bool{false, true} {
		name := "schema_dependency"
		if migrationOnly {
			name = "migration_only_dependency"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			base := fstest.MapFS{
				"reports/module.yaml":                        file("depends_on: [core]\n"),
				"reports/schema/v.sql":                       file(env.SQL("CREATE OR REPLACE VIEW v@on AS SELECT id FROM t")),
				"reports/migrations/20260102000000_init.sql": file("SELECT 1"),
			}
			table := env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id")
			if migrationOnly {
				base["core/migrations/20260101000000_init.sql"] = file(table)
			} else {
				base["core/schema/t.sql"] = file(table)
				base["core/migrations/20260101000000_init.sql"] = file("SELECT 1")
				// Use a real unchanged lock for the dependency, as a normal
				// project does when refreshing only its consumer.
				d, err := one(testEngine(t, env, chtest.Database(t, env), base).
					RefreshSchemas(ctx, engine.Modules("core")))
				if err != nil {
					t.Fatal(err)
				}
				base = withDump(base, d)
			}
			head := maps.Clone(base)
			head["reports/migrations/20260103000000_change.sql"] = file(env.SQL(
				"CREATE OR REPLACE VIEW v@on AS SELECT id, id + 1 AS next_id FROM t"))
			history := chtest.Database(t, env)
			d, err := one(testEngine(t, env, history, head).RefreshSchemas(ctx,
				engine.BaseFS(base), engine.Modules("reports")))
			if err != nil {
				t.Fatal(err)
			}
			if d.Module != "reports" || len(d.Files) != 1 || d.Files[0].Object != "v" ||
				!strings.Contains(string(d.Files[0].Content), "next_id") {
				t.Fatalf("unexpected refreshed files: %+v", d.Files)
			}
			if d.Lock.Objects["v"].After["t"] == "" {
				t.Fatal("missing dependency on t in refreshed lock")
			}
			// The reverse DROP proof removes only reports' objects.
			if n := chtest.Scalar[uint64](t, history, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 't'"); n != 1 {
				t.Fatalf("unrefreshed dependency t was dropped: count %d", n)
			}
			if n := chtest.Scalar[uint64](t, history, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'v'"); n != 0 {
				t.Fatalf("refreshed view v was not dropped: count %d", n)
			}
		})
	}
}

// Refreshing a consumer must not silently accept a hand-edited dependency.
// Both scratch installs succeed, but only the second sees the edited HEAD file.
func TestRefreshRefusesEditedDependency(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	ctx := t.Context()
	base := fstest.MapFS{
		"core/schema/t.sql":                          file(env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY id")),
		"core/migrations/20260101000000_init.sql":    file("SELECT 1"),
		"reports/module.yaml":                        file("depends_on: [core]\n"),
		"reports/schema/v.sql":                       file(env.SQL("CREATE OR REPLACE VIEW v@on AS SELECT id FROM t")),
		"reports/migrations/20260102000000_init.sql": file("SELECT 1"),
	}
	d, err := one(testEngine(t, env, chtest.Database(t, env), base).RefreshSchemas(ctx, engine.Modules("core")))
	if err != nil {
		t.Fatal(err)
	}
	base = withDump(base, d)
	head := maps.Clone(base)
	head["core/schema/t.sql"] = file(env.SQL("CREATE TABLE IF NOT EXISTS t@on (id UInt64, extra UInt8) ENGINE = MergeTree ORDER BY id"))
	_, err = one(testEngine(t, env, chtest.Database(t, env), head).RefreshSchemas(ctx,
		engine.BaseFS(base), engine.Modules("reports")))
	var pe *engine.ProofError
	if !errors.As(err, &pe) || len(pe.Diffs) != 1 || pe.Diffs[0].Object != "core/t" {
		t.Fatalf("expected a dependency proof failure, got %v", err)
	}
}

// A migration-only dependency may use placeholders outside refresh places.
// Copying its columns must not freeze those values into a generated schema.
func TestRefreshRefusesUnresolvedDependencyCopy(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server suffices for the provenance check")
	}
	base := fstest.MapFS{
		"core/migrations/20260101000000_init.sql": file("CREATE TABLE IF NOT EXISTS src (id UInt64 DEFAULT ${N}) " +
			"ENGINE = MergeTree ORDER BY id"),
		"reports/module.yaml":                        file("depends_on: [core]\n"),
		"reports/schema/v.sql":                       file("CREATE OR REPLACE VIEW v AS SELECT id FROM src"),
		"reports/migrations/20260102000000_init.sql": file("SELECT 1"),
	}
	for _, tail := range []string{"", " ENGINE = MergeTree ORDER BY id"} {
		head := maps.Clone(base)
		head["reports/migrations/20260103000000_copy.sql"] = file("CREATE TABLE IF NOT EXISTS copy AS src" + tail)
		e := testEngine(t, env, chtest.Database(t, env), head, engine.WithVars(engine.Vars{"N": "300"}))
		_, err := e.RefreshSchemas(t.Context(), engine.BaseFS(base), engine.Modules("reports"))
		var pe *engine.ProvenanceError
		if !errors.As(err, &pe) || !strings.Contains(err.Error(), "unresolved placeholder") {
			t.Fatalf("expected unresolved source refusal: %v", err)
		}
	}
}

// An external source is an import of concrete structure, not a reference to
// the parameterization of a tracked local table with the same name.
func TestRefreshImportsExternalCopy(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server suffices for testing external source provenance")
	}
	ctx := t.Context()
	external := chtest.Database(t, env)
	execOK(t, external, "CREATE TABLE src (id UInt64) ENGINE = MergeTree ORDER BY id SETTINGS parts_to_throw_insert = 400")
	base := fstest.MapFS{
		"m/schema/src.sql": file("CREATE TABLE IF NOT EXISTS src (id UInt64) ENGINE = MergeTree ORDER BY id " +
			"SETTINGS parts_to_throw_insert = ${N}"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	vars := engine.WithVars(engine.Vars{"N": "300"})
	first, err := one(testEngine(t, env, chtest.Database(t, env), base, vars).
		RefreshSchemas(ctx, engine.Modules("m")))
	if err != nil {
		t.Fatal(err)
	}
	base = withDump(base, first)
	head := maps.Clone(base)
	head["m/migrations/20260102000000_copy.sql"] = file("CREATE TABLE IF NOT EXISTS copied AS " +
		dbName(t, external) + ".src;\nCREATE TABLE IF NOT EXISTS indirect AS copied;")
	refresh := func(fsys fstest.MapFS) (*engine.Dump, error) {
		eng := testEngine(t, env, chtest.Database(t, env), fsys, vars) //nolint:contextcheck // test-scoped DB
		return one(eng.RefreshSchemas(ctx, engine.BaseFS(base), engine.Modules("m")))
	}
	d, err := refresh(head)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"copied", "indirect"} {
		lo, ok := d.Lock.Objects[name]
		if !ok || !strings.Contains(lo.DDL, "parts_to_throw_insert = 400") || strings.Contains(lo.DDL, "${N}") {
			t.Fatalf("%s lock: %+v", name, lo)
		}
	}
	for _, f := range d.Files {
		if f.Object != "src" && (!strings.Contains(string(f.Content), "parts_to_throw_insert = 400") ||
			strings.Contains(string(f.Content), "${N}")) {
			t.Fatalf("%s imported file: %s", f.Object, f.Content)
		}
	}
	// Even an external import cannot erase a binding the author supplied in HEAD.
	head["m/schema/copied.sql"] = file("CREATE TABLE IF NOT EXISTS copied (id UInt64) ENGINE = MergeTree ORDER BY id " +
		"SETTINGS parts_to_throw_insert = ${N}")
	_, err = refresh(head)
	var pe *engine.ProvenanceError
	if !errors.As(err, &pe) {
		t.Fatalf("expected refusal of a known binding loss, got %v", err)
	}
}
