//go:build integration

package engine

import (
	"context"
	"database/sql"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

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
	scratch := func(context.Context) (*sql.DB, func() error, error) {
		// chtest registers cleanup of each isolated database with the test.
		return chtest.Database(t, env), func() error { return nil }, nil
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
	if vars["QUEUE_A_KAFKA_BROKER_LIST"] != "kafka:9092" {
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
	if next["QUEUE_A_KAFKA_BROKER_LIST_2"] != "kafka:9092" {
		t.Fatal("new object did not receive an independent collision-safe name")
	}
	for _, f := range updated.Files {
		s := string(f.Content)
		switch f.Object {
		case "events":
			if !strings.Contains(s, "label") || !strings.Contains(s, "${TTL_DAYS}") {
				t.Fatal("ALTER lost the binding or new column")
			}
		case "queue_a":
			if !strings.Contains(s, "${TOPIC_PREFIX}") || !strings.Contains(s, "${QUEUE_A_KAFKA_BROKER_LIST}") {
				t.Fatal("old bindings lost")
			}
		case "queue-a":
			if !strings.Contains(s, "${QUEUE_A_KAFKA_BROKER_LIST_2}") || strings.Contains(s, "${TOPIC_PREFIX}") {
				t.Fatal("new object inherited an unrelated binding")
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
	if string(repeated.Lock.Marshal()) != string(updated.Lock.Marshal()) || len(repeated.Files) != len(updated.Files) {
		t.Fatal("repeat changed lock")
	}
	for i, f := range repeated.Files {
		if f.Path != updated.Files[i].Path || string(f.Content) != string(updated.Files[i].Content) {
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
	e, err := New(a, fsys, WithScratch(func(context.Context) (*sql.DB, func() error, error) {
		return chtest.Database(t, env), func() error { return nil }, nil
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
}

func TestIndependentSchemaBindingDefinition(t *testing.T) {
	vars := Vars{"CH_DB": "dev", "SUFFIX": "events"}
	def, err := independentBindingDefinition("CREATE TABLE queue (s String) ENGINE = Kafka SETTINGS kafka_topic_list = '${CH_DB}.${SUFFIX}'", vars)
	if err != nil {
		t.Fatal(err)
	}
	if got := def.bindings["setting.kafka_topic_list"]; got != "'${CH_DB}.${SUFFIX}'" {
		t.Fatal("database variable expression was not preserved")
	}
	// A database variable in an unsupported structural position must not
	// bypass address validation. This narrow slice has no qualified-name
	// or dictionary-query binding contract.
	_, err = independentBindingDefinition("CREATE TABLE events (`${CH_DB}` UInt64) ENGINE = MergeTree ORDER BY tuple()", vars)
	if err == nil || !strings.Contains(err.Error(), "unsupported placeholder") {
		t.Fatalf("expected unsupported structural placeholder refusal, got %v", err)
	}
}
