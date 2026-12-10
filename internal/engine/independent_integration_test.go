//go:build integration

package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// Keep single-module fixtures focused while exercising the same project-wide
// implementation. No second single-module production algorithm is needed.
func (e *Engine) independentSchema(ctx context.Context, vars Vars) (*Dump, Vars, error) {
	dumps, values, err := e.independentSchemas(ctx, vars, independentScope{isolated: true})
	if err != nil {
		return nil, nil, err
	}
	if len(dumps) != 1 {
		panic("single-module fixture expected exactly one dump")
	}
	return dumps[0], values, nil
}

func TestIndependentSchemaVerticalSlice(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		// chtest registers cleanup of each isolated database with the test.
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}
	newEngine := func(fsys fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, fsys, WithScratch(scratch), WithDump(DumpConfig{DatabaseVar: "CH_DB"}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	const queue = " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.events', kafka_group_name = 'g', kafka_format = 'JSONEachRow'"
	exec("CREATE TABLE queue_a" + queue)
	exec("CREATE TABLE events (id UInt64, ts DateTime) ENGINE = MergeTree ORDER BY id TTL ts + INTERVAL 7 DAY")
	e := newEngine(fsys)
	initial, vars, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if vars["KAFKA_BROKERS"] != "kafka:9092" {
		t.Fatal("initial broker binding missing")
	}
	vars["TOPIC_PREFIX"] = "dev."
	vars["TTL_DAYS"] = "7"
	for i, f := range initial.Files {
		bindings := map[string]string{}
		switch f.Object {
		case "queue_a":
			bindings["setting.kafka_topic_list"] = "'${TOPIC_PREFIX}events'"
		case "events":
			bindings["ttl"] = "ts + INTERVAL ${TTL_DAYS} DAY"
		}
		content, bindErr := ddl.Bind(string(f.Content), bindings, false)
		if bindErr != nil {
			t.Fatal(bindErr)
		}
		initial.Files[i].Content = []byte(content)
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	previous, err := writtenFS(fsys, p, []*Dump{initial})
	if err != nil {
		t.Fatal(err)
	}
	exec("ALTER TABLE events ADD COLUMN label String")
	exec("CREATE TABLE `queue-a`" + queue)
	e = newEngine(previous)
	updated, next, err := e.independentSchema(ctx, vars)
	if err != nil {
		t.Fatal(err)
	}
	if next["KAFKA_BROKERS"] != "kafka:9092" {
		t.Fatal("new object did not reuse broker binding")
	}
	for _, f := range updated.Files {
		s := string(f.Content)
		switch f.Object {
		case "events":
			if !strings.Contains(s, "label") || !strings.Contains(s, "${TTL_DAYS}") {
				t.Fatal("ALTER lost the binding or new column")
			}
		case "queue_a":
			if !strings.Contains(s, "${TOPIC_PREFIX}") || !strings.Contains(s, "${KAFKA_BROKERS}") {
				t.Fatal("old bindings lost")
			}
		case "queue-a":
			if !strings.Contains(s, "${KAFKA_BROKERS}") || !strings.Contains(s, "${TOPIC_PREFIX}") {
				t.Fatal("new object did not reuse compatible bindings")
			}
		}
	}
	p, err = e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(previous, p, []*Dump{updated})
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(current)
	repeated, _, err := e.independentSchema(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated.Lock.Marshal(), updated.Lock.Marshal()) || len(repeated.Files) != len(updated.Files) {
		t.Fatal("repeat changed lock")
	}
	for i, f := range repeated.Files {
		if f.Path != updated.Files[i].Path || !bytes.Equal(f.Content, updated.Files[i].Content) {
			t.Fatal("repeat changed files")
		}
	}
	b := chtest.Database(t, env)
	targetValues := maps.Clone(next)
	targetValues["TOPIC_PREFIX"] = "stage."
	targetValues["TTL_DAYS"] = "14"
	target, err := New(b, current, WithVars(targetValues), WithDump(DumpConfig{DatabaseVar: "CH_DB"}))
	if err != nil {
		t.Fatal(err)
	}
	target, err = target.ForScratch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	refuse := func(reason string) {
		t.Helper()
		candidate, values, err := e.independentSchema(ctx, next)
		if candidate != nil || values != nil || err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal %q, got %v", reason, err)
		}
	}
	exec("DROP TABLE queue_a SYNC")
	exec("CREATE TABLE queue_a" + strings.Replace(queue, "dev.events", "different.events", 1))
	refuse("source lock")
	exec("DROP TABLE queue_a SYNC")
	exec("CREATE TABLE queue_a" + queue)
	exec("ALTER TABLE events REMOVE TTL")
	refuse("missing address ttl")
	// Explicit model edit removes the binding instead of silently forgetting it.
	edited := maps.Clone(current)
	for _, f := range updated.Files {
		if f.Object == "events" {
			edited["m/schema/"+f.Path] = &fstest.MapFile{Data: []byte("CREATE TABLE events (id UInt64, ts DateTime, label String) ENGINE = MergeTree ORDER BY id")}
		}
	}
	e = newEngine(edited)
	accepted, _, err := e.independentSchema(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range accepted.Files {
		if f.Object == "events" && (strings.Contains(string(f.Content), "${TTL_DAYS}") || strings.Contains(string(f.Content), "TTL ")) {
			t.Fatal("explicitly removed binding or TTL survived refresh")
		}
	}
	exec("RENAME TABLE queue_a TO queue_renamed")
	refuse("authored object missing")
	t.Log("independent path preserved bindings, restored changed profile, refused mismatches, missing address and rename")
}

func TestIndependentSchemaRestoreRefusal(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	if _, err := a.ExecContext(ctx, "CREATE TABLE lc_probe (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY x SETTINGS allow_suspicious_low_cardinality_types = 1"); err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	e, err := New(a, fsys, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	candidate, values, err := e.independentSchema(ctx, nil)
	if candidate != nil || values != nil || err == nil || !strings.Contains(err.Error(), "restore proof") {
		t.Fatalf("expected refusal at restore proof, got %v", err)
	}
	if got := chtest.Strings(t, a, "SELECT name FROM system.tables WHERE database = currentDatabase()"); len(got) != 1 || got[0] != "lc_probe" {
		t.Fatal("source was modified")
	}
	// The caller explicitly declares the omitted creation-only fact in the
	// model. Keep it in the SQL file, not in the canonical server lock.
	authored := maps.Clone(fsys)
	authored["m/schema/lc_probe.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE lc_probe (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY x SETTINGS allow_suspicious_low_cardinality_types = 1")}
	e, err = New(a, authored, WithScratch(e.opts.scratch))
	if err != nil {
		t.Fatal(err)
	}
	candidate, values, err = e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const setting = "allow_suspicious_low_cardinality_types"
	if len(candidate.Files) != 1 || !strings.Contains(string(candidate.Files[0].Content), setting) || strings.Contains(candidate.Lock.Objects["lc_probe"].DDL, setting) {
		t.Fatal("creation-only fact not retained exclusively in schema")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(authored, p, []*Dump{candidate})
	if err != nil {
		t.Fatal(err)
	}
	e, err = New(a, current, WithScratch(e.opts.scratch))
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := e.independentSchema(ctx, values)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated.Files[0].Content, candidate.Files[0].Content) || !bytes.Equal(repeated.Lock.Marshal(), candidate.Lock.Marshal()) {
		t.Fatal("creation-only declaration was unstable")
	}
	t.Log("missing creation-only setting refused; explicit model declaration restored successfully and remained stable")
}

func TestIndependentSchemaBindingDefinition(t *testing.T) {
	vars := Vars{"CH_DB": "dev", "SUFFIX": "events"}
	def, err := independentBindingDefinition("CREATE TABLE queue (s String) ENGINE = Kafka SETTINGS kafka_topic_list = '${CH_DB}.${SUFFIX}'", "CH_DB", vars)
	if err != nil {
		t.Fatal(err)
	}
	if got := def.bindings["setting.kafka_topic_list"]; got != "'${CH_DB}.${SUFFIX}'" {
		t.Fatal("database variable expression was not preserved")
	}
	// A database variable in an unsupported structural position must not
	// bypass address validation. This narrow slice has no qualified-name
	// or dictionary-query binding contract.
	_, err = independentBindingDefinition("CREATE TABLE events (`${CH_DB}` UInt64) ENGINE = MergeTree ORDER BY tuple()", "CH_DB", vars)
	if err == nil || !strings.Contains(err.Error(), "unsupported placeholder") {
		t.Fatalf("expected unsupported structural placeholder refusal, got %v", err)
	}
}

func TestIndependentSchemaDictionary(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	db, err := ddl.CurrentDatabase(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	const table = "CREATE TABLE countries (id UInt64, name String) ENGINE = MergeTree ORDER BY id"
	dict := "CREATE DICTIONARY dict_countries (id UInt64, name String) PRIMARY KEY id " +
		"SOURCE(CLICKHOUSE(USER 'default' PASSWORD 'modhouse' DB '" + db + "' QUERY 'SELECT id, name FROM `" + db + "`.countries')) " +
		"LIFETIME(0) LAYOUT(FLAT())"
	for _, q := range []string{table, dict} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal("fixture creation failed")
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithDump(DumpConfig{DatabaseVar: "CH_DB"}), WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	d, values, err := e.independentSchema(ctx, nil)
	if d != nil || values != nil || err == nil || !strings.Contains(err.Error(), "declare source.password") {
		t.Fatalf("expected explicit credential binding refusal, got %v", err)
	}
	// Use the existing dump's transformed query as the initial model, then
	// explicitly author the credential and user bindings.
	raw, err := e.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range raw.Files {
		if f.Object != "dict_countries" {
			continue
		}
		content, bindErr := ddl.Bind(string(f.Content), map[string]string{"source.password": "'${DICT_PASSWORD}'", "source.user": "'${DICT_USER}'"}, false)
		if bindErr != nil {
			t.Fatal(bindErr)
		}
		raw.Files[i].Content = []byte(content)
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	prior, err := writtenFS(fsys, p, []*Dump{raw})
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(prior)
	if candidate, next, err := e.independentSchema(ctx, Vars{"DICT_USER": "default"}); candidate != nil || next != nil || err == nil {
		t.Fatal("missing credential accepted")
	}
	d, values, err = e.independentSchema(ctx, Vars{"DICT_USER": "default", "DICT_PASSWORD": "modhouse"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Portable == nil || len(d.Portable.Variables) != 1 {
		t.Fatal("missing explicit masked credential report")
	}
	v := d.Portable.Variables[0]
	if !v.Required || v.Value != "" || v.Name != "DICT_PASSWORD" || v.Place != "source.password" {
		t.Fatal("unexpected credential metadata")
	}
	for _, f := range d.Files {
		if f.Object == "dict_countries" {
			if !strings.Contains(string(f.Content), "${DICT_PASSWORD}") || !strings.Contains(string(f.Content), "${CH_DB}") ||
				strings.Contains(string(f.Content), "[HIDDEN]") || strings.Contains(string(f.Content), "modhouse") || strings.Contains(string(f.Content), db) {
				t.Fatal("dictionary not safely parameterized")
			}
		}
	}
	if !strings.Contains(d.Lock.Objects["dict_countries"].DDL, "[HIDDEN]") {
		t.Fatal("masked lock lost password marker")
	}
	// A second independent refresh must preserve the authored binding.
	p, err = e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(prior, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(current).independentSchema(ctx, values)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("dictionary lock changed on repeat")
	}
	b := chtest.Database(t, env)
	target, err := New(b, current, WithVars(values), WithDump(DumpConfig{DatabaseVar: "CH_DB"}))
	if err != nil {
		t.Fatal(err)
	}
	target, err = target.ForScratch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Install(ctx); err != nil {
		t.Fatal("target restore failed")
	}
	if _, err := b.ExecContext(ctx, "INSERT INTO countries VALUES (1, 'fr')"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ExecContext(ctx, "SYSTEM RELOAD DICTIONARY dict_countries"); err != nil {
		t.Fatal("target dictionary reload failed")
	}
	targetDB, err := ddl.CurrentDatabase(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if got := chtest.Strings(t, b, "SELECT dictGet('"+targetDB+".dict_countries', 'name', toUInt64(1))"); len(got) != 1 || got[0] != "fr" {
		t.Fatal("target dictionary lookup failed")
	}
	// Native refresh must use exactly the same credential reconciliation,
	// starting with the declared model rather than the live source.
	native, err := New(chtest.Database(t, env), current, WithVars(values), WithDump(DumpConfig{DatabaseVar: "CH_DB"}), WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	nativeDumps, err := native.RefreshSchemas(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(nativeDumps) != 1 || nativeDumps[0].Portable == nil || len(nativeDumps[0].Portable.Variables) != 1 ||
		nativeDumps[0].Portable.Variables[0] != v {
		t.Fatal("native refresh lost the declared credential metadata")
	}
	for _, f := range nativeDumps[0].Files {
		if f.Object == "dict_countries" && (!strings.Contains(string(f.Content), "${DICT_PASSWORD}") ||
			strings.Contains(string(f.Content), "[HIDDEN]") || strings.Contains(string(f.Content), "modhouse")) {
			t.Fatal("native refresh lost or exposed credential")
		}
	}
	t.Log("explicit dictionary credential preserved by independent and native refresh, masked field reported without value, repeat and target lookup passed")
}

func TestIndependentSchemaViews(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id")
	exec("CREATE TABLE report (id UInt64) ENGINE = MergeTree ORDER BY id")
	exec("CREATE MATERIALIZED VIEW mv_events TO report AS SELECT id FROM events")
	exec("CREATE VIEW report_view AS SELECT id FROM report")
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	d, vars, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 4 || d.Lock.Objects["mv_events"].After["events"] != "fires_on" ||
		d.Lock.Objects["mv_events"].After["report"] != "to" {
		t.Fatal("missing MV dependencies")
	}
	if _, ok := d.Lock.Objects["report_view"].After["report"]; !ok {
		t.Fatal("view dependency missing")
	}
	if got := chtest.Strings(t, a, "SELECT toString(count()) FROM events"); len(got) != 1 || got[0] != "0" {
		t.Fatal("graph probe modified source")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(current).independentSchema(ctx, vars)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("repeat changed graph lock")
	}
	b := chtest.Database(t, env)
	target, err := New(b, current)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ExecContext(ctx, "INSERT INTO events VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	if got := chtest.Strings(t, b, "SELECT toString(id) FROM report_view"); len(got) != 1 || got[0] != "42" {
		t.Fatal("restored MV and view did not propagate data")
	}
	// Refreshable views require explicit initial-refresh semantics, which
	// the catalog cannot recover. Do not conflate them with ordinary MVs.
	exec("CREATE MATERIALIZED VIEW rmv_events REFRESH EVERY 1 HOUR TO report EMPTY AS SELECT id FROM events")
	d, vars, err = newEngine(current).independentSchema(ctx, nil)
	if d != nil || vars != nil || err == nil || !strings.Contains(err.Error(), "refreshable views require explicit authored EMPTY") {
		t.Fatalf("expected explicit RMV refusal, got %v", err)
	}
	t.Log("local MV and view restored, references proved on scratch only, RMV refused")
}

func TestIndependentSchemaRefreshableEmpty(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	const source = "CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id"
	const target = "CREATE TABLE report (id UInt64) ENGINE = MergeTree ORDER BY id"
	const view = "CREATE MATERIALIZED VIEW rmv_events REFRESH EVERY 1 DAY TO report EMPTY AS SELECT id FROM events"
	for _, q := range []string{source, target, view} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	d, values, err := e.independentSchema(ctx, nil)
	if d != nil || values != nil || err == nil || !strings.Contains(err.Error(), "explicit authored EMPTY") {
		t.Fatalf("expected refusal without explicit initial-refresh policy, got %v", err)
	}
	fsys["m/schema/rmv_events.sql"] = &fstest.MapFile{Data: []byte(view)}
	e = newEngine(fsys)
	d, values, err = e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Lock.Objects["rmv_events"].Kind != "rmv" {
		t.Fatal("expected refreshable view lock entry")
	}
	var rmvSQL string
	for _, f := range d.Files {
		if f.Object == "rmv_events" {
			rmvSQL = string(f.Content)
		}
	}
	if !strings.Contains(rmvSQL, "EMPTY") || strings.Contains(d.Lock.Objects["rmv_events"].DDL, "EMPTY") {
		t.Fatal("EMPTY must be retained in the file, not the canonical lock")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(current).independentSchema(ctx, values)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("repeat changed RMV lock")
	}
	for _, f := range repeated.Files {
		if f.Object == "rmv_events" && string(f.Content) != rmvSQL {
			t.Fatal("repeat changed RMV file")
		}
	}
	// Install the candidate RMV definition after seeding its source. The
	// explicit EMPTY declaration must suppress the initial refresh; a manual
	// refresh must still populate the destination.
	b := chtest.Database(t, env)
	for _, q := range []string{source, target, "INSERT INTO events VALUES (42)", rmvSQL} {
		if _, err := b.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if got := chtest.Strings(t, b, "SELECT toString(count()) FROM report"); len(got) != 1 || got[0] != "0" {
		t.Fatal("EMPTY RMV performed initial refresh")
	}
	for _, q := range []string{"SYSTEM REFRESH VIEW rmv_events", "SYSTEM WAIT VIEW rmv_events"} {
		if _, err := b.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if got := chtest.Strings(t, b, "SELECT toString(id) FROM report"); len(got) != 1 || got[0] != "42" {
		t.Fatal("manual refresh of restored RMV failed")
	}
	t.Log("RMV without explicit EMPTY refused; declared EMPTY retained; manual refresh populated target")
}

func TestIndependentSchemaModules(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE core_events (id UInt64) ENGINE = MergeTree ORDER BY id")
	exec("CREATE VIEW reports_events AS SELECT id FROM core_events")
	fsys := fstest.MapFS{
		"core/module.yaml":    {Data: []byte("prefix: core_\n")},
		"reports/module.yaml": {Data: []byte("prefix: reports_\ndepends_on: [core]\n")},
	}
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(scratch))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	dumps, vars, err := e.independentSchemas(ctx, nil, independentScope{isolated: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 2 || dumps[0].Module != "core" || dumps[1].Module != "reports" ||
		len(dumps[0].Files) != 1 || len(dumps[1].Files) != 1 ||
		dumps[1].Lock.Objects["reports_events"].After["core_events"] == "" {
		t.Fatal("missing module ownership or cross-module dependency")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, dumps)
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(current)
	repeated, _, err := e.independentSchemas(ctx, vars, independentScope{isolated: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range repeated {
		if !bytes.Equal(d.Lock.Marshal(), dumps[i].Lock.Marshal()) {
			t.Fatal("module lock changed on repeat")
		}
	}
	b := chtest.Database(t, env)
	target, err := New(b, current)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ExecContext(ctx, "INSERT INTO core_events VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	if got := chtest.Strings(t, b, "SELECT toString(id) FROM reports_events"); len(got) != 1 || got[0] != "42" {
		t.Fatal("restored cross-module view failed")
	}
	refuse := func(owners map[string]string, reason string) {
		t.Helper()
		candidate, values, err := e.independentSchemas(ctx, vars, independentScope{isolated: true, owners: owners})
		if candidate != nil || values != nil || err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal %q, got %v", reason, err)
		}
	}
	refuse(map[string]string{"core_events": "reports"}, "conflicting ownership")
	refuse(map[string]string{"nonexistent": "core"}, "unknown owner or source object")
	exec("CREATE TABLE outside (id UInt64) ENGINE = MergeTree ORDER BY id")
	refuse(nil, "unassigned source object")
	refuse(map[string]string{"outside": "core"}, "owner prefix mismatch")
	t.Log("whole project restored; ownership conflicts and unassigned objects refused")
}

func TestIndependentSchemaModuleBindings(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	const queue = " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.events', kafka_group_name = 'g', kafka_format = 'JSONEachRow'"
	for _, name := range []string{"queue_a", "`queue-a`"} {
		if _, err := a.ExecContext(ctx, "CREATE TABLE "+name+queue); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{
		"core/module.yaml":           {Data: []byte("")},
		"reports/module.yaml":        {Data: []byte("")},
		"reports/schema/queue_a.sql": {Data: []byte("CREATE TABLE queue_a (s String) ENGINE = Kafka SETTINGS kafka_broker_list = '${KAFKA_BROKERS}', kafka_topic_list = 'dev.events', kafka_group_name = 'g', kafka_format = 'JSONEachRow'")},
	}
	e, err := New(a, fsys, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	vars := Vars{"KAFKA_BROKERS": "kafka:9092"}
	dumps, next, err := e.independentSchemas(ctx, vars, independentScope{isolated: true, owners: map[string]string{"queue-a": "core"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 2 || len(dumps[0].Files) != 1 || len(dumps[1].Files) != 1 ||
		!strings.Contains(string(dumps[0].Files[0].Content), "${KAFKA_BROKERS}") ||
		!strings.Contains(string(dumps[1].Files[0].Content), "${KAFKA_BROKERS}") ||
		next["KAFKA_BROKERS"] != "kafka:9092" || len(vars) != 1 {
		t.Fatal("cross-module name reservation or input isolation failed")
	}
	// A native refresh can select one module without regenerating its
	// dependencies. Existing dependency bindings still reserve reusable names.
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	facts, err := e.dumpFacts(ctx, p, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	prior, declared, err := readPriorModel(p, "", vars, "")
	if err != nil {
		t.Fatal(err)
	}
	facts.owners, err = independentOwners(p, facts, declared, map[string]string{"queue-a": "core"})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := e.generateCatalog(ctx, p, facts, prior, maps.Clone(vars), "core")
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 1 || selected[0].Module != "core" || len(selected[0].Files) != 1 ||
		!strings.Contains(string(selected[0].Files[0].Content), "${KAFKA_BROKERS}") ||
		selected[0].Portable == nil {
		t.Fatal("selected generation lost dependency bindings or parameter metadata")
	}
	for _, v := range selected[0].Portable.Variables {
		if next[v.Name] != v.Value || v.Object != "queue-a" {
			t.Fatal("generated variable metadata differs from project-wide allocation")
		}
	}
	// A late failure in the second module must never yield the already staged
	// first module. Same project and allocation path, mismatched source value.
	dumps, next, err = e.independentSchemas(ctx, Vars{"KAFKA_BROKERS": "wrong:9092"}, independentScope{isolated: true, owners: map[string]string{"queue-a": "core"}})
	if dumps != nil || next != nil || err == nil || !strings.Contains(err.Error(), "source lock") {
		t.Fatalf("expected full-project proof refusal, got %v", err)
	}
	t.Log("later module binding reserved before allocation; late failure returned no partial result")
}

func TestIndependentSchemaFinalProof(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE VIEW v AS SELECT id FROM events",
	} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	var remaining []uint64
	attempts := 0
	failFinal := false
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		attempts++
		if failFinal && attempts == 1 {
			return nil, nil, errors.New("injected final scratch failure")
		}
		b := chtest.DatabaseContext(scratchCtx, t, env)
		return b, func() error {
			var n uint64
			if err := b.QueryRowContext(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('events', 'v')").Scan(&n); err != nil {
				return err
			}
			remaining = append(remaining, n)
			return nil
		}, nil
	}
	e, err := New(a, fsys, WithScratch(scratch))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := e.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if raw.Lock.Objects["v"].Confirmed("events") {
		t.Fatal("fixture must require graph metadata refinement")
	}
	d, _, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Lock.Objects["v"].Confirmed("events") || attempts != 1 || len(remaining) != 1 || remaining[0] != 0 {
		t.Fatalf("expected one structural install and reverse-order drop without falsely confirming dependencies; attempts=%d remaining=%v", attempts, remaining)
	}
	if n := chtest.Scalar[uint64](t, a, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('events', 'v')"); n != 2 {
		t.Fatal("reverse-order proof touched source")
	}
	failFinal = true
	attempts = 0
	remaining = nil
	d, values, err := e.independentSchema(ctx, nil)
	if d != nil || values != nil || err == nil || !strings.Contains(err.Error(), "injected final scratch failure") {
		t.Fatalf("expected final install failure to return no candidate, got %v", err)
	}
	t.Log("single structural install; reverse-order drop ran on scratch only; failed proof returned nothing")
}

func TestIndependentSchemaExternalJournal(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE app_events (id UInt64) ENGINE = MergeTree ORDER BY id")
	exec("CREATE TABLE external_migration_journal (id UInt64) ENGINE = MergeTree ORDER BY id")
	exec("INSERT INTO external_migration_journal VALUES (1)")
	exec("CREATE VIEW app_view AS SELECT id FROM app_events")
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("prefix: app_\n")}}
	drift := false
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		if drift {
			drift = false
			exec("CREATE TABLE app_unexpected (id UInt64) ENGINE = MergeTree ORDER BY id")
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(scratch))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	const journal = "external_migration_journal"
	refuse := func(owners map[string]string, reason string, exclude ...string) {
		t.Helper()
		dumps, values, err := e.independentSchemas(ctx, nil, independentScope{isolated: true, owners: owners, exclude: exclude})
		if dumps != nil || values != nil || err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal %q, got %v", reason, err)
		}
	}
	refuse(nil, "owner prefix mismatch")
	refuse(nil, "existing ordinary MergeTree", "external_*")
	refuse(nil, "duplicate or managed exclusion", journal, journal)
	refuse(map[string]string{journal: "m"}, "duplicate or managed exclusion", journal)
	dumps, values, err := e.independentSchemas(ctx, nil, independentScope{isolated: true, exclude: []string{journal}})
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 1 || len(dumps[0].Files) != 2 || len(dumps[0].Lock.Objects) != 2 {
		t.Fatal("unexpected scoped artifact")
	}
	if _, ok := dumps[0].Lock.Objects[journal]; ok {
		t.Fatal("excluded journal in lock")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, dumps)
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(current)
	repeated, _, err := e.independentSchemas(ctx, values, independentScope{isolated: true, exclude: []string{journal}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated[0].Lock.Marshal(), dumps[0].Lock.Marshal()) {
		t.Fatal("repeat changed scoped lock")
	}
	b := chtest.Database(t, env)
	target, err := New(b, current)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if n := chtest.Scalar[uint64](t, b, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'external_migration_journal'"); n != 0 {
		t.Fatal("external journal restored")
	}
	if n := chtest.Scalar[uint64](t, a, "SELECT count() FROM external_migration_journal"); n != 1 {
		t.Fatal("source journal modified")
	}
	exec("CREATE VIEW app_journal_view AS SELECT id FROM external_migration_journal")
	refuse(nil, "depends on excluded object", journal)
	exec("DROP VIEW app_journal_view")
	refuse(nil, "duplicate or managed exclusion", "app_events")
	drift = true
	refuse(nil, "source changed during proof", journal)
	t.Log("external journal excluded only from source scope; dependencies, wildcard and late source drift refused")
}

func TestIndependentSchemaKafkaConsumer(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// This CI has no broker. Loopback port 1 deliberately points to no
	// Kafka service; no live consumer group or delivery is tested here.
	const queue = "CREATE TABLE queue (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '127.0.0.1:1', kafka_topic_list = 'dev.events', kafka_group_name = 'dev_g', kafka_format = 'JSONEachRow'"
	exec(queue)
	exec("CREATE TABLE events (id UInt64) ENGINE = MergeTree ORDER BY id")
	exec("CREATE MATERIALIZED VIEW consume_events TO events AS SELECT id FROM queue")
	exec("CREATE VIEW report AS SELECT id FROM events")
	fsys := fstest.MapFS{
		"m/module.yaml": {Data: []byte("")},
		"m/schema/queue.sql": {Data: []byte(strings.NewReplacer("127.0.0.1:1", "${BROKERS}", "dev.events", "${TOPIC_PREFIX}events", "dev_g", "${GROUP_PREFIX}g").Replace(queue))},
	}
	attempts := 0
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			attempts++
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	vars := Vars{"BROKERS": "127.0.0.1:1", "TOPIC_PREFIX": "dev.", "GROUP_PREFIX": "dev_"}
	dumps, values, err := e.independentSchemas(ctx, vars, independentScope{})
	if dumps != nil || values != nil || err == nil || !strings.Contains(err.Error(), "requires isolated standalone environment") || attempts != 0 {
		t.Fatalf("expected default refusal before scratch creation, got %v (attempts=%d)", err, attempts)
	}
	scope := independentScope{isolated: true}
	dumps, values, err = e.independentSchemas(ctx, vars, scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 1 || len(dumps[0].Files) != 4 {
		t.Fatal("unexpected restored model")
	}
	d := dumps[0]
	mv := d.Lock.Objects["consume_events"]
	if mv.After["queue"] != "fires_on" || mv.After["events"] != "to" {
		t.Fatal("Kafka consumer dependencies missing")
	}
	for _, f := range d.Files {
		if f.Object == "queue" {
			for _, binding := range []string{"${BROKERS}", "${TOPIC_PREFIX}events", "${GROUP_PREFIX}g"} {
				if !strings.Contains(string(f.Content), binding) {
					t.Fatal("Kafka consumer binding lost")
				}
			}
		}
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, dumps)
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(current)
	repeated, _, err := e.independentSchemas(ctx, values, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated[0].Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("Kafka graph lock changed on repeat")
	}
	exec("CREATE MATERIALIZED VIEW duplicate_consumer TO events AS SELECT id FROM queue")
	before := attempts
	dumps, _, err = e.independentSchemas(ctx, vars, scope)
	if err != nil || len(dumps) != 1 || len(dumps[0].Files) != 5 || attempts != before+1 {
		t.Fatalf("expected multiple consumers to restore structurally, got %v", err)
	}
	t.Log("Kafka consumer and multiple consumer DDL restored in isolated environment; no broker delivery tested")
}

func TestIndependentSchemaKafkaProducer(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(q string) {
		t.Helper()
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// No broker is reachable in this fixture. The test proves the restored
	// graph and absence of probe writes, not Kafka message delivery.
	const queue = "CREATE TABLE outbox (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '127.0.0.1:1', kafka_topic_list = 'dev.out', kafka_group_name = 'dev_g', kafka_format = 'JSONEachRow'"
	exec(queue)
	for _, name := range []string{"events", "intermediate", "safe_events"} {
		exec("CREATE TABLE "+name+" (id UInt64) ENGINE = MergeTree ORDER BY id")
	}
	exec("CREATE MATERIALIZED VIEW stage_events TO intermediate AS SELECT id FROM events")
	exec("CREATE MATERIALIZED VIEW publish_events TO outbox AS SELECT id FROM intermediate")
	fsys := fstest.MapFS{
		"m/module.yaml": {Data: []byte("")},
		"m/schema/outbox.sql": {Data: []byte(strings.NewReplacer("127.0.0.1:1", "${BROKERS}", "dev.out", "${TOPIC_PREFIX}out", "dev_g", "${GROUP_PREFIX}g").Replace(queue))},
	}
	var databases []string
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			b := chtest.DatabaseContext(scratchCtx, t, env)
			name, err := ddl.CurrentDatabase(ctx, b)
			if err != nil {
				return nil, nil, err
			}
			databases = append(databases, name)
			return b, func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	vars := Vars{"BROKERS": "127.0.0.1:1", "TOPIC_PREFIX": "dev.", "GROUP_PREFIX": "dev_"}
	dumps, values, err := e.independentSchemas(ctx, vars, independentScope{})
	if dumps != nil || values != nil || err == nil || !strings.Contains(err.Error(), "requires isolated standalone environment") || len(databases) != 0 {
		t.Fatalf("expected default refusal before scratch creation, got %v", err)
	}
	scope := independentScope{isolated: true}
	dumps, values, err = e.independentSchemas(ctx, vars, scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 1 || len(dumps[0].Files) != 6 {
		t.Fatal("unexpected restored producer model")
	}
	d := dumps[0]
	mv := d.Lock.Objects["publish_events"]
	if mv.After["intermediate"] != "fires_on" || mv.After["outbox"] != "to" {
		t.Fatal("Kafka producer dependencies missing")
	}
	for _, f := range d.Files {
		if f.Object == "outbox" {
			for _, binding := range []string{"${BROKERS}", "${TOPIC_PREFIX}out", "${GROUP_PREFIX}g"} {
				if !strings.Contains(string(f.Content), binding) {
					t.Fatal("Kafka producer binding lost")
				}
			}
		}
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, dumps)
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(current)
	repeated, _, err := e.independentSchemas(ctx, values, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated[0].Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("Kafka producer graph lock changed on repeat")
	}
	// Structural generation must not run any model-data insertion probe,
	// even for an ordinary local table. State table writes are separate.
	exec("SYSTEM FLUSH LOGS")
	for _, db := range databases {
		var unsafe, safe uint64
		err := a.QueryRowContext(ctx, "SELECT countIf(position(query, 'INSERT INTO `events`') = 1 OR position(query, 'INSERT INTO `intermediate`') = 1 OR position(query, 'INSERT INTO `outbox`') = 1), countIf(position(query, 'INSERT INTO `safe_events`') = 1) FROM system.query_log WHERE current_database = ? AND query_kind = 'Insert'", db).Scan(&unsafe, &safe)
		if err != nil {
			t.Fatal(err)
		}
		if unsafe != 0 || safe != 0 {
			t.Fatalf("structural proof issued model INSERT probes: unsafe=%d safe=%d", unsafe, safe)
		}
	}
	// A mixed endpoint is a behavioral policy, not a structural restriction.
	exec("CREATE MATERIALIZED VIEW consume_outbox TO safe_events AS SELECT id FROM outbox")
	before := len(databases)
	dumps, _, err = e.independentSchemas(ctx, vars, scope)
	if err != nil || len(dumps) != 1 || len(dumps[0].Files) != 7 || len(databases) != before+1 {
		t.Fatalf("expected mixed endpoint to restore structurally, got %v", err)
	}
	t.Log("Kafka producer and mixed endpoint restored; query_log confirms no model insert probes")
}

func TestIndependentSchemaHomogeneousCluster(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() {
		t.Skip("ON CLUSTER topology only")
	}
	ctx := t.Context()
	sourceEnv, a := chtest.NewDatabase(t, env)
	replicaEnv := sourceEnv
	replicaEnv.DSN = env.ReplicaDSN(t, 1, sourceEnv.Database())
	remote := chtest.Open(t, replicaEnv)
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	const definition = "CREATE TABLE events (id UInt64, ts DateTime) ENGINE = MergeTree ORDER BY id TTL ts + INTERVAL 7 DAY"
	exec(a, env.SQL("CREATE TABLE events@on (id UInt64, ts DateTime) ENGINE = MergeTree ORDER BY id TTL ts + INTERVAL 7 DAY"))
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	attempts := 0
	dirtyScratch := false
	scratch := func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		attempts++
		bEnv, b := chtest.NewDatabaseContext(scratchCtx, t, env)
		if dirtyScratch {
			rEnv := bEnv
			rEnv.DSN = env.ReplicaDSN(t, 1, bEnv.Database())
			exec(chtest.OpenContext(scratchCtx, t, rEnv), "CREATE TABLE stray (id UInt64) ENGINE = MergeTree ORDER BY id")
		}
		return b, func() error { return nil }, nil
	}
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithScratch(scratch), WithTopology(Topology{Cluster: "{cluster}", InsertQuorum: env.Replicas()}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(fsys)
	dumps, vars, err := e.independentSchemas(ctx, nil, independentScope{})
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 1 || len(dumps[0].Files) != 1 || !strings.Contains(string(dumps[0].Files[0].Content), "ON CLUSTER") {
		t.Fatal("cluster schema did not preserve cluster placement")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	current, err := writtenFS(fsys, p, dumps)
	if err != nil {
		t.Fatal(err)
	}
	e = newEngine(current)
	repeated, _, err := e.independentSchemas(ctx, vars, independentScope{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated[0].Lock.Marshal(), dumps[0].Lock.Marshal()) {
		t.Fatal("repeat changed cluster lock")
	}
	if n := chtest.Scalar[uint64](t, remote, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'events'"); n != 1 {
		t.Fatal("remote source object was removed by reverse proof")
	}
	refuse := func(reason string, before int) {
		t.Helper()
		candidate, values, err := e.independentSchemas(ctx, vars, independentScope{})
		if candidate != nil || values != nil || err == nil || !strings.Contains(err.Error(), reason) || attempts != before {
			t.Fatalf("expected cluster refusal %q, got %v (attempts=%d want=%d)", reason, err, attempts, before)
		}
	}
	exec(remote, "ALTER TABLE events ADD COLUMN divergent UInt64")
	refuse("different DDL", attempts)
	exec(remote, "ALTER TABLE events DROP COLUMN divergent")
	exec(remote, "CREATE TABLE stray (id UInt64) ENGINE = MergeTree ORDER BY id")
	refuse("unexpected object stray", attempts)
	exec(remote, "DROP TABLE stray SYNC")
	exec(remote, "DROP TABLE events SYNC")
	refuse("missing objects", attempts)
	exec(remote, definition)
	dirtyScratch = true
	refuse("scratch preflight", attempts+1)
	t.Log("homogeneous cluster restored and reverse-proved; remote DDL drift, extra/missing objects and dirty remote scratch refused")
}

func TestIndependentSchemaLocalStorage(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// The real Umami schema uses ReplacingMergeTree sources, projections,
	// AggregatingMergeTree targets and aggregate-state materialized views.
	for _, q := range []string{
		"CREATE TABLE events (id UInt64, version UInt64, amount UInt64) ENGINE = ReplacingMergeTree(version) ORDER BY id SETTINGS deduplicate_merge_projection_mode = 'drop'",
		"ALTER TABLE events ADD PROJECTION by_amount (SELECT * ORDER BY amount)",
		"CREATE TABLE totals (id UInt64, amount AggregateFunction(sum, UInt64)) ENGINE = AggregatingMergeTree ORDER BY id",
		"CREATE MATERIALIZED VIEW aggregate_events TO totals AS SELECT id, sumState(amount) AS amount FROM events GROUP BY id",
	} {
		exec(a, q)
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	newEngine := func(db *sql.DB, project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(db, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(a, fsys)
	d, vars, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 3 || len(d.Lock.Objects) != 3 {
		t.Fatal("unexpected local storage model")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(a, staged).independentSchema(ctx, vars)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("local storage lock changed on repeat")
	}
	for i, f := range d.Files {
		if f.Path != repeated.Files[i].Path || !bytes.Equal(f.Content, repeated.Files[i].Content) {
			t.Fatalf("local storage file changed on repeat: %s", f.Path)
		}
	}
	b := chtest.Database(t, env)
	target := newEngine(b, staged)
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	for _, db := range []*sql.DB{a, b} {
		exec(db, "INSERT INTO events VALUES (1, 1, 7), (2, 1, 11)")
		if got := chtest.Scalar[uint64](t, db, "SELECT sumMerge(amount) FROM totals"); got != 18 {
			t.Fatalf("unexpected aggregate result: %d", got)
		}
	}
	t.Log("ReplacingMergeTree source with projection and AggregatingMergeTree target restored; aggregate results and repeated artifacts match")
}

func TestIndependentSchemaSummingAndCollapsing(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		"CREATE TABLE events (id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE totals (id UInt64, amount UInt64) ENGINE = SummingMergeTree(amount) ORDER BY id",
		"CREATE MATERIALIZED VIEW totals_mv TO totals AS SELECT id, amount FROM events",
		"CREATE TABLE sessions (id UInt64, sign Int8, version UInt64) ENGINE = VersionedCollapsingMergeTree(sign, version) ORDER BY id",
	} {
		exec(a, q)
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	newEngine := func(db *sql.DB, project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(db, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(a, fsys)
	d, vars, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 4 || len(d.Lock.Objects) != 4 {
		t.Fatal("unexpected local storage model")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(a, staged).independentSchema(ctx, vars)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated.Files) != len(d.Files) || !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("lock changed on repeat")
	}
	for i, f := range d.Files {
		if f.Path != repeated.Files[i].Path || !bytes.Equal(f.Content, repeated.Files[i].Content) {
			t.Fatalf("file changed on repeat: %s", f.Path)
		}
	}
	b := chtest.Database(t, env)
	if _, err := newEngine(b, staged).Install(ctx); err != nil {
		t.Fatal(err)
	}
	for _, db := range []*sql.DB{a, b} {
		exec(db, "INSERT INTO events VALUES (1, 7), (1, 11)")
		exec(db, "INSERT INTO sessions VALUES (1, 1, 1), (1, -1, 1), (1, 1, 2)")
		if got := chtest.Scalar[uint64](t, db, "SELECT sum(amount) FROM totals FINAL"); got != 18 {
			t.Fatalf("unexpected summing result: %d", got)
		}
		if got := chtest.Scalar[uint64](t, db, "SELECT count() FROM sessions FINAL"); got != 1 {
			t.Fatalf("unexpected collapsing result: %d", got)
		}
	}
}

func TestIndependentSchemaImplicitMV(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(a, "CREATE TABLE events (id UInt64, amount UInt64) ENGINE = MergeTree ORDER BY id")
	exec(a, "CREATE MATERIALIZED VIEW totals ENGINE = SummingMergeTree ORDER BY id AS SELECT id, amount FROM events")
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	newEngine := func(db *sql.DB, project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(db, project, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := newEngine(a, fsys)
	d, vars, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 || d.Lock.Objects["totals"].After["events"] != "fires_on" {
		t.Fatal("implicit storage or dependency missing")
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := newEngine(a, staged).independentSchema(ctx, vars)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated.Files) != len(d.Files) || !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("implicit MV lock changed on repeat")
	}
	for i, f := range d.Files {
		if f.Path != repeated.Files[i].Path || !bytes.Equal(f.Content, repeated.Files[i].Content) {
			t.Fatalf("implicit MV file changed: %s", f.Path)
		}
	}
	b := chtest.Database(t, env)
	if _, err := newEngine(b, staged).Install(ctx); err != nil {
		t.Fatal(err)
	}
	for _, db := range []*sql.DB{a, b} {
		exec(db, "INSERT INTO events VALUES (1, 7), (1, 11)")
		if got := chtest.Scalar[uint64](t, db, "SELECT sum(amount) FROM totals"); got != 18 {
			t.Fatalf("unexpected implicit MV result: %d", got)
		}
	}
}

func TestIndependentSchemaGeneratedDatabaseBinding(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	db, err := ddl.CurrentDatabase(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE events_data (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE all_events AS events_data ENGINE = Merge('"+db+"', '^events_data$')",
		"CREATE VIEW pv AS SELECT id FROM events_data WHERE id < {n:UInt64}",
		"CREATE VIEW c AS SELECT id FROM "+db+".pv(n = 10)",
	} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	attempts := 0
	newEngine := func(project fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(a, project, WithDump(DumpConfig{DatabaseVar: "CH_DB"}), WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
			if err := scratchCtx.Err(); err != nil {
				return nil, nil, err
			}
			attempts++
			return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	scope := independentScope{isolated: true}
	e := newEngine(fsys)
	d, vars, err := e.independentSchemas(ctx, nil, scope)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := writtenFS(fsys, p, d)
	if err != nil {
		t.Fatal(err)
	}
	const mergePath = "m/schema/all_events.sql"
	if !strings.Contains(string(staged[mergePath].Data), "${CH_DB}") {
		t.Fatal("database parameter missing from generated Merge definition")
	}
	repeated, _, err := newEngine(staged).independentSchemas(ctx, vars, scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeated) != 1 || !bytes.Equal(repeated[0].Lock.Marshal(), d[0].Lock.Marshal()) {
		t.Fatal("generated database parameter lock changed")
	}
	for i, f := range d[0].Files {
		if f.Path != repeated[0].Files[i].Path || !bytes.Equal(f.Content, repeated[0].Files[i].Content) {
			t.Fatalf("generated database parameter file changed: %s", f.Path)
		}
	}
	// The previous database reference is valid even when the visible
	// definition changes. The new argument must come from the catalog.
	if _, err := a.ExecContext(ctx, "CREATE OR REPLACE VIEW c AS SELECT id FROM "+db+".pv(n = 20)"); err != nil {
		t.Fatal(err)
	}
	changed, _, err := newEngine(staged).independentSchemas(ctx, vars, scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range changed[0].Files {
		if f.Object == "c" && (!strings.Contains(string(f.Content), "${CH_DB}") || !strings.Contains(string(f.Content), "n = 20")) {
			t.Fatal("changed view lost database binding or new argument")
		}
	}
	// A manually authored structural placeholder is not a generated
	// database qualifier. Location validation must refuse it before restore.
	bad := maps.Clone(staged)
	bad["m/schema/events_data.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE events_data (`${CH_DB}` UInt64) ENGINE = MergeTree ORDER BY tuple()")}
	before := attempts
	candidate, next, err := newEngine(bad).independentSchemas(ctx, vars, scope)
	if candidate != nil || next != nil || err == nil || !strings.Contains(err.Error(), "generated database binding not reproduced") || attempts != before {
		t.Fatalf("expected refusal before scratch for invented database binding, got %v", err)
	}
}

func TestIndependentSchemaGroupedKafka(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone only")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE a (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '127.0.0.1:1', kafka_topic_list = 'prod.orders', kafka_group_name = 'reporting', kafka_format = 'JSONEachRow'",
		"CREATE TABLE b (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '127.0.0.1:1', kafka_topic_list = 'prod.payments', kafka_group_name = 'reporting', kafka_format = 'JSONEachRow'",
		"CREATE TABLE c (id UInt64) ENGINE = Kafka SETTINGS kafka_broker_list = '127.0.0.1:2', kafka_topic_list = 'prod.orders', kafka_group_name = 'reporting', kafka_format = 'JSONEachRow'",
	} {
		if _, err := a.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": {Data: []byte("")}}
	e, err := New(a, fsys, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	d, vars, err := e.independentSchema(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Vars{"KAFKA_BROKERS": "127.0.0.1:1", "KAFKA_BROKERS_2": "127.0.0.1:2", "KAFKA_TOPIC_PREFIX": "prod.", "KAFKA_GROUP": "reporting"}
	if !maps.Equal(vars, want) || len(d.Files) != 3 {
		t.Fatal("expected four variables for nine parameterizable places")
	}
	for _, f := range d.Files {
		if !strings.Contains(string(f.Content), "${KAFKA_GROUP}") {
			t.Fatal("consumer group was not shared")
		}
		suffix := "orders"
		if f.Object == "b" {
			suffix = "payments"
		}
		if !strings.Contains(string(f.Content), "${KAFKA_TOPIC_PREFIX}"+suffix) {
			t.Fatal("topic prefix was not shared")
		}
	}
	p, err := e.Load()
	if err != nil {
		t.Fatal(err)
	}
	prior, err := writtenFS(fsys, p, []*Dump{d})
	if err != nil {
		t.Fatal(err)
	}
	next, err := New(a, prior, WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
		if err := scratchCtx.Err(); err != nil {
			return nil, nil, err
		}
		return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	repeated, values, err := next.independentSchema(ctx, vars)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(vars, values) || !bytes.Equal(repeated.Lock.Marshal(), d.Lock.Marshal()) {
		t.Fatal("repeat changed grouped variables or lock")
	}
}

// TestNativeCatalogPipeline exercises the replacement contract on actual native
// migrations: no executed SQL trace enters the candidate generator. Both the initial and subsequent refresh use the public engine method.
func TestNativeCatalogPipeline(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("standalone migration source")
	}
	ctx := t.Context()
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	const firstVersion = 20260101000000
	const lastVersion = 20260102000000
	base := fstest.MapFS{
		"m/schema/events.sql": file("CREATE TABLE IF NOT EXISTS events (id UInt64) ENGINE = MergeTree ORDER BY id"),
		"m/schema/queue.sql": file("CREATE TABLE IF NOT EXISTS queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = '${BROKERS}', kafka_topic_list = 'dev.events', kafka_group_name = 'g', kafka_format = 'JSONEachRow'"),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	vars := Vars{"BROKERS": "kafka:9092"}
	newEngine := func(fsys fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(chtest.Database(t, env), fsys, WithAppliedBy("test"), WithVars(vars),
			WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
				if err := scratchCtx.Err(); err != nil {
					return nil, nil, err
				}
				return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
			}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	initial := newEngine(base)
	p, err := initial.Load()
	if err != nil {
		t.Fatal(err)
	}
	first, err := initial.RefreshSchemas(ctx, Modules("m"))
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Lock.Migration != firstVersion {
		t.Fatal("initial migration boundary missing")
	}
	// The same catalog and authored SQL must produce identical model
	// artifacts regardless of the native migration files available.
	model := maps.Clone(base)
	delete(model, "m/migrations/20260101000000_init.sql")
	catalog, err := New(initial.db, model, WithVars(vars))
	if err != nil {
		t.Fatal(err)
	}
	modelProject, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	facts, err := catalog.dumpFacts(ctx, modelProject, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	prior, _, err := readPriorModel(modelProject, "", vars, "")
	if err != nil {
		t.Fatal(err)
	}
	withoutJournal, err := catalog.generateCatalog(ctx, modelProject, facts, prior, maps.Clone(vars), "m")
	if err != nil {
		t.Fatal(err)
	}
	withJournal, err := catalog.generateCatalog(ctx, p, facts, prior, maps.Clone(vars), "m")
	if err != nil {
		t.Fatal(err)
	}
	if withJournal[0].Lock.Migration != 0 ||
		!bytes.Equal(withJournal[0].Lock.Marshal(), withoutJournal[0].Lock.Marshal()) {
		t.Fatal("catalog output depends on native migration metadata")
	}
	for i, f := range withJournal[0].Files {
		if !bytes.Equal(f.Content, withoutJournal[0].Files[i].Content) {
			t.Fatalf("catalog SQL depends on migration metadata: %s", f.Path)
		}
	}
	locked, err := writtenFS(base, p, first)
	if err != nil {
		t.Fatal(err)
	}
	headFS := maps.Clone(locked)
	headFS["m/migrations/20260102000000_change.sql"] = file("ALTER TABLE events ADD COLUMN note String;\n" +
		"CREATE TABLE queue_new (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.new', kafka_group_name = 'g', kafka_format = 'JSONEachRow';")
	e := newEngine(headFS)
	p, err = e.Load()
	if err != nil {
		t.Fatal(err)
	}
	dumps, err := e.RefreshSchemas(ctx, BaseFS(locked), Modules("m"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dumps) != 1 || len(dumps[0].Files) != 3 || dumps[0].Lock.Migration != lastVersion {
		t.Fatal("candidate lost native migration boundary or objects")
	}
	for _, f := range dumps[0].Files {
		switch f.Object {
		case "events":
			if !strings.Contains(string(f.Content), "note") {
				t.Fatal("migration result not reflected in catalog")
			}
		case "queue", "queue_new":
			if !strings.Contains(string(f.Content), "${BROKERS}") {
				t.Fatal("existing binding not preserved or reused")
			}
		}
	}
	if dumps[0].Portable == nil || len(dumps[0].Portable.Variables) == 0 {
		t.Fatal("new variable metadata missing")
	}
	for _, v := range dumps[0].Portable.Variables {
		if !v.Required {
			vars[v.Name] = v.Value
		}
	}
	current, err := writtenFS(headFS, p, dumps)
	if err != nil {
		t.Fatal(err)
	}
	again, err := newEngine(current).RefreshSchemas(ctx, BaseFS(current), Modules("m"))
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 1 || !bytes.Equal(again[0].Lock.Marshal(), dumps[0].Lock.Marshal()) {
		t.Fatal("repeated native refresh changed the lock")
	}
	for _, f := range again[0].Files {
		if !f.Verbatim || !bytes.Equal(f.Content, current["m/schema/"+f.Path].Data) {
			t.Fatalf("repeated native refresh changed %s", f.Path)
		}
	}
}


// TestNativeCatalogCluster exercises the public refresh pipeline with native
// migrations and replicated state tables in both supported cluster modes.
func TestNativeCatalogCluster(t *testing.T) {
	env := chtest.LoadEnv(t)
	if !env.IsCluster() && !env.IsReplicated() {
		t.Skip("cluster topology only")
	}
	args, quorum := independentKeeperArgs, env.Replicas()
	if env.IsReplicated() {
		args, quorum = "", 2
	}
	ctx := t.Context()
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	fsys := fstest.MapFS{
		"m/schema/events.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS events@on (id UInt64) ENGINE = @replicated(events) ORDER BY id")),
		"m/schema/local.sql": file(env.SQL("CREATE TABLE IF NOT EXISTS local@on (id UInt64) ENGINE = MergeTree ORDER BY id")),
		"m/schema/view_events.sql": file(env.SQL("CREATE VIEW IF NOT EXISTS view_events@on AS SELECT id FROM events")),
		"m/migrations/20260101000000_init.sql": file("SELECT 1"),
	}
	// A literal cluster name and local table must survive generation and
	// restore without treating the cluster name as an arbitrary resource.
	if !env.IsReplicated() {
		fsys["m/schema/events.sql"] = file(env.SQL("CREATE TABLE IF NOT EXISTS events@on (id UInt64) ENGINE = ReplicatedMergeTree("+independentKeeperArgs+") ORDER BY id"))
		fsys["m/schema/dist_events.sql"] = file(env.SQL("CREATE TABLE IF NOT EXISTS dist_events@on AS events ENGINE = Distributed('"+env.Cluster+"', currentDatabase(), events, id)"))
	}
	newEngine := func(model fstest.MapFS) *Engine {
		t.Helper()
		e, err := New(chtest.Database(t, env), model,
			WithAppliedBy("test"), WithTopology(Topology{Cluster: "{cluster}", Replicated: env.IsReplicated(), InsertQuorum: quorum}),
			WithDump(DumpConfig{ReplicatedArgs: args, DatabaseVar: "CH_DB"}),
			WithScratch(func(scratchCtx context.Context) (*sql.DB, func() error, error) {
				if err := scratchCtx.Err(); err != nil {
					return nil, nil, err
				}
				return chtest.DatabaseContext(scratchCtx, t, env), func() error { return nil }, nil
			}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	initial := newEngine(fsys)
	p, err := initial.Load()
	if err != nil {
		t.Fatal(err)
	}
	first, err := initial.RefreshSchemas(ctx, Modules("m"))
	if err != nil {
		t.Fatal(err)
	}
	base, err := writtenFS(fsys, p, first)
	if err != nil {
		t.Fatal(err)
	}
	head := maps.Clone(base)
	head["m/migrations/20260102000000_add.sql"] = file(env.SQL("ALTER TABLE events@on ADD COLUMN note String"))
	e := newEngine(head)
	dumps, err := e.RefreshSchemas(ctx, BaseFS(base), Modules("m"))
	if err != nil {
		t.Fatal(err)
	}
	wantObjects := 3
	if !env.IsReplicated() {
		wantObjects++
	}
	if len(dumps) != 1 || len(dumps[0].Files) != wantObjects || dumps[0].Lock.Migration != 20260102000000 {
		t.Fatal("native cluster candidate lost objects or migration boundary")
	}
	if !env.IsReplicated() && dumps[0].Lock.Objects["dist_events"].After["events"] != "engine" {
		t.Fatal("Distributed target missing from lock")
	}
	for _, f := range dumps[0].Files {
		if f.Object != "events" {
			continue
		}
		content := string(f.Content)
		if !strings.Contains(content, "note") || !strings.Contains(content, "ReplicatedMergeTree") {
			t.Fatal("replicated definition or migration result lost")
		}
		if env.IsReplicated() {
			if strings.Contains(content, "ReplicatedMergeTree(") || strings.Contains(content, "ON CLUSTER") {
				t.Fatal("Replicated database definition must omit explicit Keeper arguments and ON CLUSTER")
			}
		} else if !strings.Contains(content, independentKeeperArgs) {
			t.Fatal("portable Keeper template lost")
		}
	}
	// The source database must remain intact after reverse-order proof.
	if n := chtest.Scalar[uint64](t, e.db, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name IN ('events','local','view_events')"); n != 3 {
		t.Fatal("restore proof removed source objects")
	}
}
