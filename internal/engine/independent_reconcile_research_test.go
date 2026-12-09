//go:build integration && corpus && research

package engine_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// researchReconcile is an isolated prototype, not a production API. The model
// owns bindings by logical object/address. The caller supplies a fresh, quiescent
// source and receives a candidate only after source lock validation.
// Scope: one module, visible scalar bindings, standalone, no creation-only facts.
// The restore proof is deliberately independent of this reconciliation step.
func researchReconcile(ctx context.Context, previous []engine.DumpFile, raw, suggestions *engine.Dump,
	dbVar string, vars engine.Vars, validate func(*engine.Dump, engine.Vars) error,
) (*engine.Dump, engine.Vars, error) {
	type authored struct {
		file engine.DumpFile
		bind map[string]string
	}
	old := make(map[string]authored)
	used := make(map[string]bool)
	for name := range vars {
		used[name] = true
	}
	used[dbVar] = true
	for _, f := range previous {
		src := string(f.Content)
		sts := sqlfile.Statements(src)
		if len(sts) != 1 {
			return nil, nil, fmt.Errorf("%s: expected one definition", f.Object)
		}
		places := sqlfile.DefinitionPlaces(sts[0])
		bind := make(map[string]string)
		for _, ph := range envsub.ScanAt(src) {
			if !ph.Valid {
				return nil, nil, fmt.Errorf("%s: malformed placeholder", f.Object)
			}
			used[ph.Name] = true
			if ph.Name == dbVar {
				continue
			}
			found := false
			for address, p := range places {
				if ph.Off >= p.Off && ph.Off < p.End {
					bind[address] = src[p.Off:p.End]
					found = true
					break
				}
			}
			if !found {
				return nil, nil, fmt.Errorf("%s: unsupported authored placeholder", f.Object)
			}
		}
		old[f.Object] = authored{file: f, bind: bind}
	}
	current := make(map[string]bool)
	for _, f := range raw.Files {
		current[f.Object] = true
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if !current[name] && len(old[name].bind) != 0 {
			return nil, nil, fmt.Errorf("%s: authored object missing; explicitly remove or move its bindings", name)
		}
	}

	// Copy mutable fields so refusal never mutates the inputs.
	out := *raw
	out.Files = slices.Clone(raw.Files)
	lock := *raw.Lock
	lock.Objects = maps.Clone(raw.Lock.Objects)
	out.Lock = &lock
	values := maps.Clone(vars)
	for i, f := range out.Files {
		prior, exists := old[f.Object]
		bind := maps.Clone(prior.bind)
		if exists && len(bind) > 0 {
			before, after := string(prior.file.Content), string(f.Content)
			if prior.file.Kind != f.Kind || sqlfile.ScanRefs(before).Engine != sqlfile.ScanRefs(after).Engine ||
				sqlfile.SourceType(sqlfile.Statements(before)[0]) != sqlfile.SourceType(sqlfile.Statements(after)[0]) {
				return nil, nil, fmt.Errorf("%s: incompatible object kind/engine/source", f.Object)
			}
		}
		// Conservative automatic suggestions only for newly discovered objects.
		// An existing literal stays literal, including an explicit author edit
		// that removed a binding. Reserve all old names before allocation.
		if !exists {
			bind = make(map[string]string)
			for _, v := range suggestions.Portable.Variables {
				if v.Object != f.Object {
					continue
				}
				if v.Required {
					return nil, nil, fmt.Errorf("%s: required value outside prototype scope", f.Object)
				}
				name := v.Name
				for n := 2; used[name]; n++ {
					name = v.Name + "_" + strconv.Itoa(n)
				}
				used[name] = true
				values[name] = v.Value
				bind[v.Place] = "'${" + name + "}'"
			}
		}
		content, err := ddl.Bind(string(f.Content), bind, false)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: missing address %s", f.Object, err.Address)
		}
		entry := out.Lock.Objects[f.Object]
		entry.DDL, err = ddl.Bind(entry.DDL, bind, true)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: missing lock address %s", f.Object, err.Address)
		}
		out.Files[i].Content = []byte(content)
		out.Lock.Objects[f.Object] = entry
	}
	// The prototype accepts no catalog-masked values or new secret bindings.
	// Equality of masked values cannot prove a successful parameter reconciliation.
	for _, f := range out.Files {
		if strings.Contains(string(f.Content), "[HIDDEN]") || strings.Contains(out.Lock.Objects[f.Object].DDL, "[HIDDEN]") {
			return nil, nil, fmt.Errorf("%s: masked value outside prototype scope", f.Object)
		}
	}
	if err := validate(&out, values); err != nil {
		return nil, nil, fmt.Errorf("source lock validation failed: %w", err)
	}
	return &out, values, nil
}

func TestResearchIndependentReconcile(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	const queue = " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.events', kafka_group_name = 'group', kafka_format = 'JSONEachRow'"
	execOK(t, a, "CREATE TABLE queue_a"+queue)
	execOK(t, a, "CREATE TABLE events (id UInt64, ts DateTime) ENGINE = MergeTree ORDER BY id TTL ts + INTERVAL 7 DAY")
	vars := engine.Vars{"CH_DB": dbName(t, a), "QUEUE_A_KAFKA_BROKER_LIST": "kafka:9092", "TOPIC_PREFIX": "dev.", "TTL_DAYS": "7"}
	newEngine := func(fsys fstest.MapFS, values engine.Vars) *engine.Engine {
		return testEngine(t, env, a, fsys, engine.WithVars(values), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	initial, err := newEngine(fsys, vars).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range initial.Files {
		bind := map[string]string{}
		switch f.Object {
		case "queue_a":
			bind["setting.kafka_broker_list"] = "'${QUEUE_A_KAFKA_BROKER_LIST}'"
			bind["setting.kafka_topic_list"] = "'${TOPIC_PREFIX}events'"
		case "events":
			bind["ttl"] = "ts + INTERVAL ${TTL_DAYS} DAY"
		default:
			t.Fatalf("unexpected object %s", f.Object)
		}
		content, err := ddl.Bind(string(f.Content), bind, false)
		if err != nil {
			t.Fatal(err)
		}
		initial.Files[i].Content = []byte(content)
		entry := initial.Lock.Objects[f.Object]
		entry.DDL, err = ddl.Bind(entry.DDL, bind, true)
		if err != nil {
			t.Fatal(err)
		}
		initial.Lock.Objects[f.Object] = entry
	}
	if err := newEngine(withDump(fsys, initial), vars).CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	reconcile := func(previous []engine.DumpFile) (*engine.Dump, engine.Vars, error) {
		t.Helper()
		raw, err := newEngine(fsys, vars).Dump(ctx, "m")
		if err != nil {
			t.Fatal(err)
		}
		portable, err := newEngine(fsys, vars).Dump(ctx, "m", engine.Portable())
		if err != nil {
			t.Fatal(err)
		}
		return researchReconcile(ctx, previous, raw, portable, "CH_DB", vars, func(candidate *engine.Dump, values engine.Vars) error {
			return newEngine(withDump(fsys, candidate), values).CheckSchemaLock(ctx)
		})
	}
	requireRefusal := func(previous []engine.DumpFile, reason string) {
		t.Helper()
		d, _, err := reconcile(previous)
		if d != nil || err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("expected refusal %q, got %v", reason, err)
		}
	}
	execOK(t, a, "ALTER TABLE events ADD COLUMN label String")
	execOK(t, a, "CREATE TABLE `queue-a`"+queue)
	updated, values, err := reconcile(initial.Files)
	if err != nil {
		t.Fatal(err)
	}
	if values["QUEUE_A_KAFKA_BROKER_LIST_2"] != "kafka:9092" {
		t.Fatal("expected independent collision-safe variable on new object")
	}
	for _, f := range updated.Files {
		src := string(f.Content)
		switch f.Object {
		case "events":
			if !strings.Contains(src, "label") || !strings.Contains(src, "${TTL_DAYS}") {
				t.Fatal("ALTER lost new column or existing TTL binding")
			}
		case "queue_a":
			if !strings.Contains(src, "${QUEUE_A_KAFKA_BROKER_LIST}") || !strings.Contains(src, "${TOPIC_PREFIX}") {
				t.Fatal("existing bindings lost")
			}
		case "queue-a":
			if !strings.Contains(src, "${QUEUE_A_KAFKA_BROKER_LIST_2}") || strings.Contains(src, "${TOPIC_PREFIX}") {
				t.Fatal("new object inherited an unrelated old binding")
			}
		}
	}

	b := chtest.Database(t, env)
	targetValues := maps.Clone(values)
	targetValues["CH_DB"] = dbName(t, b)
	targetValues["TOPIC_PREFIX"] = "stage."
	targetValues["TTL_DAYS"] = "14"
	target := testEngine(t, env, b, withDump(fsys, updated), engine.WithVars(targetValues), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("ALTER retained authored TTL; new object received collision-safe name; changed environment restored")

	// The generated name of queue-a is now authored by the previous schema.
	vars["QUEUE_A_KAFKA_BROKER_LIST_2"] = values["QUEUE_A_KAFKA_BROKER_LIST_2"]
	repeated, _, err := reconcile(updated.Files)
	if err != nil {
		t.Fatal(err)
	}
	if string(repeated.Lock.Marshal()) != string(updated.Lock.Marshal()) || len(repeated.Files) != len(updated.Files) {
		t.Fatal("unchanged model produced a different lock")
	}
	for i, f := range repeated.Files {
		if f.Path != updated.Files[i].Path || string(f.Content) != string(updated.Files[i].Content) {
			t.Fatal("unchanged model produced different file bytes")
		}
	}

	// A changed visible value must not silently preserve the old expression.
	execOK(t, a, "DROP TABLE queue_a SYNC")
	execOK(t, a, "CREATE TABLE queue_a"+strings.Replace(queue, "dev.events", "different.events", 1))
	requireRefusal(updated.Files, "source lock validation failed")
	execOK(t, a, "DROP TABLE queue_a SYNC")
	execOK(t, a, "CREATE TABLE queue_a"+queue)

	// A removed address must be acknowledged in the model. An explicit edit of
	// the previous schema removes that binding without requiring migration SQL.
	execOK(t, a, "ALTER TABLE events REMOVE TTL")
	requireRefusal(updated.Files, "missing address ttl")
	edited := slices.Clone(updated.Files)
	for i, f := range edited {
		if f.Object == "events" {
			// Use the current unparameterized definition as the author's
			// explicit decision to remove the TTL binding.
			raw, err := newEngine(fsys, vars).Dump(ctx, "m")
			if err != nil {
				t.Fatal(err)
			}
			for _, next := range raw.Files {
				if next.Object == f.Object {
					edited[i] = next
				}
			}
		}
	}
	if _, _, err := reconcile(edited); err != nil {
		t.Fatal(err)
	}
	execOK(t, a, "RENAME TABLE queue_a TO queue_renamed")
	requireRefusal(edited, "authored object missing")
	t.Log("changed value, removed address and unacknowledged rename refused; explicit TTL binding removal accepted")
}
