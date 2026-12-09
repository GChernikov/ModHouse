//go:build integration && corpus && research

package engine_test

import (
	"cmp"
	"database/sql"
	"maps"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// TestResearchIndependentCorpus establishes a baseline without giving the dump
// or restore engine access to migration files, existing schema files or a
// migration lock. The corpus runner alone knows the external migration format.
// Known fixture passwords are supplied explicitly; this is not recovery of secrets.
func TestResearchIndependentCorpus(t *testing.T) {
	env := chtest.LoadEnv(t)
	for _, s := range corpus {
		t.Run(s.name, func(t *testing.T) {
			if want := cmp.Or(s.topology, "single"); want != env.Topology {
				t.Skipf("written for %s topology", want)
			}
			ctx := t.Context()
			a := chtest.Database(t, env)
			var version string
			if err := a.QueryRowContext(ctx, "SELECT version()").Scan(&version); err != nil {
				t.Fatal(err)
			}
			if (s.since != "" && server.Older(version, s.since)) ||
				(s.refusedFrom != "" && !server.Older(version, s.refusedFrom)) {
				t.Skipf("unsupported source schema on %s", version)
			}
			t.Logf("source server version: %s", version)
			execMigrations(t, a, s.migrations(t, corpusVars{db: dbName(t, a), password: "modhouse"}))
			// The empty module is a temporary adapter to the current project API.
			// Preserve corpus module configuration (topology/ownership), but no SQL.
			fsys := fstest.MapFS{"c/module.yaml": file(s.module)}
			opts := []engine.Option{engine.WithRuleLevel("idempotent_ddl", engine.LevelDisabled)}
			d, err := testEngine(t, env, a, fsys, opts...).Dump(ctx, "c")
			if err != nil {
				t.Fatalf("metadata dump: %v", err)
			}
			for _, f := range d.Files {
				if strings.Contains(string(f.Content), "[HIDDEN]") {
					t.Logf("metadata alone cannot recover a hidden value in %s", f.Object)
				}
			}
			restorePasswords(d)
			b := chtest.Database(t, env)
			restored := withDump(fsys, d)
			if _, err := testEngine(t, env, b, restored, opts...).Install(ctx); err != nil {
				t.Fatalf("restore without migration files: %v", err)
			}
			diffOK(t, a, b)
			// A successful round trip on the initiating replica alone does not
			// establish that distributed DDL reached every replica. Compare both
			// catalogs against A on each additional replica, independently.
			if env.IsCluster() || env.IsReplicated() {
				for i := 1; i < env.Replicas(); i++ {
					sourceEnv, targetEnv := env, env
					sourceEnv.DSN = env.ReplicaDSN(t, i, dbName(t, a))
					targetEnv.DSN = env.ReplicaDSN(t, i, dbName(t, b))
					sourceReplica := chtest.Open(t, sourceEnv)
					targetReplica := chtest.Open(t, targetEnv)
					// Record asymmetry independently of restore fidelity. A local
					// object may be intentionally absent from another replica.
					for _, pair := range []struct {
						label string
					left, right *sql.DB
					}{
						{"source topology", a, sourceReplica},
						{"target topology", b, targetReplica},
						{"corresponding replica", sourceReplica, targetReplica},
					} {
						rep, err := engine.Diff(ctx, pair.left, pair.right)
						if err != nil {
								t.Fatal(err)
						}
						t.Logf("replica %d %s: matching=%d only_source=%v only_target=%v different=%d fires=%d", i, pair.label, rep.Matching, rep.OnlySource, rep.OnlyTarget, len(rep.Different), len(rep.Fires))
						if !rep.OK() {
							t.Errorf("replica %d %s is not equivalent", i, pair.label)
						}
					}
					// Inspect only object presence/engine, never raw DDL or secrets.
					for _, db := range []*sql.DB{a, sourceReplica, b, targetReplica} {
						got := chtest.Strings(t, db, "SELECT concat(name, ':', engine) FROM system.tables WHERE database = currentDatabase() AND name = 'tracing_data'")
						t.Logf("tracing_data presence/engine: %v", got)
					}
				}
			}
			t.Logf("metadata round trip: %d objects; fixture secrets supplied separately", len(d.Files))
		})
	}
}

// TestResearchIndependentParameters measures the current portable classifier,
// not a proposed policy. Equal broker values must not merge independent slots.
func TestResearchIndependentParameters(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	execOK(t, a, "CREATE TABLE bets_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.bets', kafka_group_name = 'bets', kafka_format = 'JSONEachRow', kafka_num_consumers = 1")
	execOK(t, a, "CREATE TABLE payments_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.payments', kafka_group_name = 'payments', kafka_format = 'JSONEachRow', kafka_num_consumers = 2")
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	eng := testEngine(t, env, a, fsys)
	first, err := eng.Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	var names = map[string]bool{}
	for _, v := range first.Portable.Variables {
		if names[v.Name] {
			t.Fatalf("duplicate parameter name %s", v.Name)
		}
		names[v.Name] = true
		t.Logf("classified: %s %s -> %s", v.Object, v.Place, v.Name)
	}
	if !names["BETS_QUEUE_KAFKA_BROKER_LIST"] || !names["PAYMENTS_QUEUE_KAFKA_BROKER_LIST"] {
		t.Fatal("equal broker values did not produce independent parameters")
	}
	for _, f := range first.Files {
		t.Logf("object %s: topic literal=%t", f.Object, strings.Contains(string(f.Content), "dev."))
	}
	second, err := eng.Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Lock.Marshal()) != string(second.Lock.Marshal()) {
		t.Error("unchanged source produced a different lock")
	}
	if len(first.Files) != len(second.Files) {
		t.Fatal("unchanged source produced different file counts")
	}
	for i, f := range first.Files {
		if f.Path != second.Files[i].Path || string(f.Content) != string(second.Files[i].Content) {
			t.Errorf("unchanged source produced a different file: %s", f.Path)
		}
	}
}

// TestResearchIndependentExplicitBindings tests the minimal architecture: a
// live dump plus author-supplied expressions keyed by object and DDL address.
// No source migration or original placeholder syntax is available.
func TestResearchIndependentExplicitBindings(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	execOK(t, a, "CREATE TABLE inbound_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.input', kafka_group_name = 'dev_42-v3', kafka_format = 'JSONEachRow', kafka_num_consumers = 1")
	execOK(t, a, "CREATE TABLE outbound_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.output', kafka_group_name = 'dev_42-output', kafka_format = 'JSONEachRow', kafka_num_consumers = 2")
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	newEngine := func(conn *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
		return testEngine(t, env, conn, fsys, engine.WithVars(vars), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	sourceVars := engine.Vars{
		"CH_DB": dbName(t, a), "BROKERS": "kafka:9092",
		"INPUT_PREFIX": "dev.", "OUTPUT_PREFIX": "dev.",
		"GROUP_PREFIX": "dev_", "GROUP_ID": "42",
		"INPUT_CONSUMERS": "1", "OUTPUT_CONSUMERS": "2",
	}
	d, err := newEngine(a, fsys, sourceVars).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	bindings := map[string]map[string]string{
		"inbound_queue": {
			"setting.kafka_broker_list": "'${BROKERS}'",
			"setting.kafka_topic_list": "'${INPUT_PREFIX}input'",
			"setting.kafka_group_name": "'${GROUP_PREFIX}${GROUP_ID}-v3'",
			"setting.kafka_num_consumers": "${INPUT_CONSUMERS}",
		},
		"outbound_queue": {
			"setting.kafka_broker_list": "'${BROKERS}'",
			"setting.kafka_topic_list": "'${OUTPUT_PREFIX}output'",
			"setting.kafka_group_name": "'${GROUP_PREFIX}${GROUP_ID}-output'",
			"setting.kafka_num_consumers": "${OUTPUT_CONSUMERS}",
		},
	}
	if len(d.Files) != len(bindings) {
		t.Fatalf("got %d objects, want %d", len(d.Files), len(bindings))
	}
	for i, f := range d.Files {
		bound, ok := bindings[f.Object]
		if !ok {
			t.Fatalf("unexpected object %s", f.Object)
		}
		content, bindErr := ddl.Bind(string(f.Content), bound, false)
		if bindErr != nil {
			t.Fatalf("schema binding for %s: %v", f.Object, bindErr)
		}
		entry := d.Lock.Objects[f.Object]
		entry.DDL, bindErr = ddl.Bind(entry.DDL, bound, true)
		if bindErr != nil {
			t.Fatalf("lock binding for %s: %v", f.Object, bindErr)
		}
		d.Files[i].Content = []byte(content)
		d.Lock.Objects[f.Object] = entry
	}
	module := withDump(fsys, d)
	// Reject a rule whose expansion disagrees with the actual source. A
	// successful restore alone would not catch this class of mistake.
	if err := newEngine(a, module, sourceVars).CheckSchemaLock(ctx); err != nil {
		t.Fatalf("source does not match its explicit bindings: %v", err)
	}
	wrong := maps.Clone(sourceVars)
	wrong["INPUT_PREFIX"] = "wrong."
	if err := newEngine(a, module, wrong).CheckSchemaLock(ctx); err == nil {
		t.Fatal("source accepted a wrong input topic prefix")
	}

	b := chtest.Database(t, env)
	targetVars := maps.Clone(sourceVars)
	targetVars["CH_DB"] = dbName(t, b)
	targetVars["INPUT_PREFIX"] = "staging.input."
	targetVars["OUTPUT_PREFIX"] = "staging.output."
	targetVars["GROUP_PREFIX"] = "stage_"
	targetVars["GROUP_ID"] = "99"
	targetVars["INPUT_CONSUMERS"] = "2"
	targetVars["OUTPUT_CONSUMERS"] = "1"
	target := newEngine(b, module, targetVars)
	if _, err := target.Install(ctx); err != nil {
		t.Fatalf("restore with different environment values: %v", err)
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatalf("target does not match its explicit bindings: %v", err)
	}
	wrong = maps.Clone(targetVars)
	wrong["OUTPUT_CONSUMERS"] = "3"
	if err := newEngine(b, module, wrong).CheckSchemaLock(ctx); err == nil {
		t.Fatal("target accepted a wrong numeric setting")
	}
}

// TestResearchIndependentHistory exercises two known non-catalog facts. The
// source queries are synthetic; the query log is read only for the isolated
// database and successful initial CREATE queries, not for other users' SQL.
func TestResearchIndependentHistory(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	for _, tc := range []struct {
		name, query, lost string
	}{
		{
			name: "create_only_setting",
			query: "CREATE TABLE lc_probe (x LowCardinality(UInt8)) ENGINE = MergeTree ORDER BY x SETTINGS allow_suspicious_low_cardinality_types = 1",
			lost: "allow_suspicious_low_cardinality_types",
		},
		{
			name: "rmv_empty",
			query: "CREATE MATERIALIZED VIEW rmv_probe REFRESH EVERY 1 DAY ENGINE = MergeTree ORDER BY x EMPTY AS SELECT toUInt64(1) AS x",
			lost: " EMPTY ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			a := chtest.Database(t, env)
			execOK(t, a, tc.query)
			execOK(t, a, "SYSTEM FLUSH LOGS")
			logged := chtest.Strings(t, a, "SELECT query FROM system.query_log WHERE type = 'QueryFinish' AND is_initial_query = 1 AND current_database = '"+dbName(t, a)+"' AND query_kind = 'Create' ORDER BY query_start_time_microseconds")
			if len(logged) != 1 || !strings.Contains(logged[0], tc.lost) {
				t.Fatalf("expected one successful CREATE retaining the lost clause, got %d rows", len(logged))
			}
			d, err := testEngine(t, env, a, fsys).Dump(ctx, "m")
			if err != nil {
				t.Fatalf("metadata dump: %v", err)
			}
			if len(d.Files) != 1 {
				t.Fatalf("expected a single object, got %d", len(d.Files))
			}
			raw := string(d.Files[0].Content)
			if tc.name == "rmv_empty" {
				if sqlfile.ScanRefs(raw).Empty || !sqlfile.ScanRefs(logged[0]).Empty {
					t.Fatal("expected catalog to lose EMPTY and executed SQL to retain it")
				}
				t.Log("catalog loses EMPTY; successful CREATE in query_log retains it")
				return
			}
			if strings.Contains(raw, tc.lost) {
				t.Fatal("expected catalog to omit the CREATE-only setting")
			}
			b := chtest.Database(t, env)
			if _, err := b.ExecContext(ctx, raw); err == nil {
				t.Fatal("expected the catalog-only CREATE to fail without the setting")
			}
			execOK(t, b, logged[0])
			diffOK(t, a, b)
			t.Log("catalog-only CREATE fails; replay of the logged CREATE restores the object")
		})
	}
}

// TestResearchIndependentRepeatedDump checks whether previous schema files can
// serve as the registry of authored expressions, without any migration source.
// It also documents a collision in the current automatic naming algorithm.
func TestResearchIndependentRepeatedDump(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	const queueDDL = " (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.events', kafka_group_name = 'dev_group', kafka_format = 'JSONEachRow'"
	execOK(t, a, "CREATE TABLE queue_a"+queueDDL)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	vars := engine.Vars{"CH_DB": dbName(t, a), "MY_BROKERS": "kafka:9092", "MY_PREFIX": "dev."}
	newEngine := func(conn *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
		return testEngine(t, env, conn, fsys, engine.WithVars(vars), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	brokerName := func(d *engine.Dump, object string) string {
		t.Helper()
		for _, v := range d.Portable.Variables {
			if v.Object == object && v.Place == "setting.kafka_broker_list" {
				return v.Name
			}
		}
		t.Fatalf("missing broker variable for %s", object)
		return ""
	}
	before, err := newEngine(a, fsys, vars).Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	oldName := brokerName(before, "queue_a")

	// An operator authors bindings once in the initial generated schema.
	initial, err := newEngine(a, fsys, vars).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(initial.Files) != 1 {
		t.Fatal("expected one object")
	}
	bound := map[string]string{
		"setting.kafka_broker_list": "'${MY_BROKERS}'",
		"setting.kafka_topic_list": "'${MY_PREFIX}events'",
	}
	fileDDL, bindErr := ddl.Bind(string(initial.Files[0].Content), bound, false)
	if bindErr != nil {
		t.Fatal(bindErr)
	}
	initial.Files[0].Content = []byte(fileDDL)
	entry := initial.Lock.Objects["queue_a"]
	entry.DDL, bindErr = ddl.Bind(entry.DDL, bound, true)
	if bindErr != nil {
		t.Fatal(bindErr)
	}
	initial.Lock.Objects["queue_a"] = entry
	previous := withDump(fsys, initial)
	if err := newEngine(a, previous, vars).CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}

	// A later external migration creates a second object. Both names normalize
	// to the same parameter prefix; the new object sorts before the old one.
	execOK(t, a, "CREATE TABLE `queue-a`"+queueDDL)
	after, err := newEngine(a, previous, vars).Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	newName := brokerName(after, "queue_a")
	if oldName == newName {
		t.Log("automatic name remained stable; collision policy may have changed")
	} else {
		t.Logf("automatic name changed after adding colliding object: %s -> %s", oldName, newName)
	}
	if brokerName(after, "queue-a") == newName {
		t.Fatal("automatic naming merged independent objects")
	}

	// Read expressions by address from the old schema, not by matching values.
	// A production implementation would validate coverage of every old binding
	// and handle auto-generated names separately; this is a focused experiment.
	oldDDL := string(previous["m/schema/queue_a.sql"].Data)
	sts := sqlfile.Statements(oldDDL)
	if len(sts) != 1 {
		t.Fatal("expected one old definition")
	}
	recovered := map[string]string{}
	for address, p := range sqlfile.DefinitionPlaces(sts[0]) {
		value := oldDDL[p.Off:p.End]
		if len(envsub.Scan(value)) > 0 {
			recovered[address] = value
		}
	}
	if !maps.Equal(recovered, bound) {
		t.Fatalf("recovered expressions differ: %v", recovered)
	}
	latest, err := newEngine(a, previous, vars).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range latest.Files {
		if f.Object != "queue_a" {
			continue
		}
		content, bindErr := ddl.Bind(string(f.Content), recovered, false)
		if bindErr != nil {
			t.Fatal(bindErr)
		}
		latest.Files[i].Content = []byte(content)
		if content != oldDDL {
			t.Error("unchanged object's authored schema file changed")
		}
		entry := latest.Lock.Objects[f.Object]
		entry.DDL, bindErr = ddl.Bind(entry.DDL, recovered, true)
		if bindErr != nil {
			t.Fatal(bindErr)
		}
		latest.Lock.Objects[f.Object] = entry
	}
	module := withDump(previous, latest)
	if err := newEngine(a, module, vars).CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	b := chtest.Database(t, env)
	targetVars := maps.Clone(vars)
	targetVars["CH_DB"] = dbName(t, b)
	targetVars["MY_PREFIX"] = "stage."
	target := newEngine(b, module, targetVars)
	if _, err := target.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	// The other table has the same source values but no authored binding.
	// The restored lock must still describe that table's literal topic.
	got := chtest.Strings(t, b, "SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = 'queue-a'")
	if len(got) != 1 || !strings.Contains(got[0], "dev.events") || strings.Contains(got[0], "stage.events") {
		t.Fatal("old binding incorrectly propagated to the new object")
	}
}


// TestResearchIndependentExternalProgram separates the external program from
// the engine: the only interface is the live ClickHouse database. The program
// computes SQL at runtime, maintains its own state table and performs a data
// migration. Neither its source nor its migration versions enter the dump.
func TestResearchIndependentExternalProgram(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() || env.HTTPURL == "" {
		t.Skip("single server with HTTP interface required")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required for external program fixture")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	dsn, err := url.Parse(env.DSN)
	if err != nil || dsn.User == nil {
		t.Fatal("test DSN must contain credentials")
	}
	password, _ := dsn.User.Password()
	const program = `
import base64
import os
import urllib.parse
import urllib.request

database = os.environ["RESEARCH_DB"]
prefix = os.environ["RESEARCH_PREFIX"]
params = urllib.parse.urlencode({"database": database, "log_comment": "research_external_program"})
endpoint = os.environ["RESEARCH_HTTP"].rstrip("/") + "/?" + params
auth = base64.b64encode((os.environ["RESEARCH_USER"] + ":" + os.environ["RESEARCH_PASSWORD"]).encode()).decode()
def execute(sql):
    req = urllib.request.Request(endpoint, data=sql.encode(), headers={"Authorization": "Basic " + auth})
    with urllib.request.urlopen(req, timeout=20) as response:
        response.read()

execute("CREATE TABLE external_migration_journal (version UInt64) ENGINE = MergeTree ORDER BY version")
execute("CREATE TABLE app_events (id UInt64) ENGINE = MergeTree ORDER BY id")
execute("ALTER TABLE app_events ADD COLUMN label String")
execute("CREATE VIEW app_events_view AS SELECT id, label FROM app_events")
topic = prefix + "events"
execute("CREATE TABLE app_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = '" + topic + "', kafka_group_name = 'research_group', kafka_format = 'JSONEachRow'")
execute("INSERT INTO app_events VALUES (1, 'seed')")
execute("INSERT INTO external_migration_journal VALUES (1)")
`
	cmd := exec.CommandContext(ctx, python, "-c", program)
	cmd.Env = append(cmd.Environ(),
		"RESEARCH_DB="+dbName(t, a),
		"RESEARCH_PREFIX=dev.",
		"RESEARCH_HTTP="+env.HTTPURL,
		"RESEARCH_USER="+dsn.User.Username(),
		"RESEARCH_PASSWORD="+password,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("external fixture failed: %v: %s", err, output)
	}

	// A run-level marker is an optional capture contract, not a migration
	// format adapter. No untagged SQL should enter this serial trace.
	execOK(t, a, "SYSTEM FLUSH LOGS")
	kinds := chtest.Strings(t, a, "SELECT query_kind FROM system.query_log WHERE type = 'QueryFinish' AND is_initial_query = 1 AND current_database = '"+dbName(t, a)+"' AND log_comment = 'research_external_program' AND query_kind IN ('Create', 'Alter') ORDER BY query_start_time_microseconds")
	if strings.Join(kinds, ",") != "Create,Create,Alter,Create,Create" {
		t.Fatalf("unexpected marked DDL trace: %v", kinds)
	}

	fsys := fstest.MapFS{"m/module.yaml": file("")}
	eng := testEngine(t, env, a, fsys)
	full, err := eng.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Files) != 4 {
		t.Fatalf("unfiltered dump must see the journal and three application objects, got %d", len(full.Files))
	}
	if _, ok := full.Lock.Objects["external_migration_journal"]; !ok {
		t.Fatal("external journal unexpectedly excluded by default")
	}
	// Current Objects is a positive selection, not a general exclusion API.
	// Scope both the dump and the comparison explicitly in the experiment.
	d, err := eng.Dump(ctx, "m", engine.Objects("app_*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 3 {
		t.Fatalf("expected three application objects, got %d", len(d.Files))
	}
	if _, ok := d.Lock.Objects["external_migration_journal"]; ok {
		t.Fatal("external journal leaked into selected lock")
	}
	b := chtest.Database(t, env)
	module := withDump(fsys, d)
	target := testEngine(t, env, b, module)
	if _, err := target.Install(ctx); err != nil {
		t.Fatalf("install of externally generated schema: %v", err)
	}
	if err := target.CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}
	rep, err := engine.Diff(ctx, a, b)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Matching != 3 || strings.Join(rep.OnlySource, ",") != "external_migration_journal" ||
		len(rep.OnlyTarget)+len(rep.Different)+len(rep.Fires) != 0 {
		t.Fatalf("unexpected scoped schema differences: %+v", rep)
	}
	if got := chtest.Strings(t, a, "SELECT toString(count()) FROM app_events"); len(got) != 1 || got[0] != "1" {
		t.Fatal("source data migration did not run")
	}
	if got := chtest.Strings(t, b, "SELECT toString(count()) FROM app_events"); len(got) != 1 || got[0] != "0" {
		t.Fatal("schema restore unexpectedly copied source data")
	}
	t.Log("external process: five marked DDL statements, three restored application objects, journal excluded by explicit scope; data migration not restored")
}


// TestResearchIndependentLifecycle demonstrates an ambiguity in carrying
// bindings forward by name/address: an identical catalog after DROP/CREATE
// does not prove that the previous binding still expresses the author's intent.
func TestResearchIndependentLifecycle(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	const create = "CREATE TABLE queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', kafka_topic_list = 'dev.events', kafka_group_name = 'group', kafka_format = 'JSONEachRow'"
	execOK(t, a, create)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	vars := engine.Vars{"CH_DB": dbName(t, a), "TOPIC_PREFIX": "dev."}
	newEngine := func(conn *sql.DB, fsys fstest.MapFS) *engine.Engine {
		return testEngine(t, env, conn, fsys, engine.WithVars(vars), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	before, err := newEngine(a, fsys).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Files) != 1 {
		t.Fatal("expected one object")
	}
	bindings := map[string]string{"setting.kafka_topic_list": "'${TOPIC_PREFIX}events'"}
	// Preserve the original catalog snapshot separately from the authored file.
	originalDDL := string(before.Files[0].Content)
	originalLock := before.Lock.Objects["queue"].DDL
	content, bindErr := ddl.Bind(originalDDL, bindings, false)
	if bindErr != nil {
		t.Fatal(bindErr)
	}
	before.Files[0].Content = []byte(content)
	entry := before.Lock.Objects["queue"]
	entry.DDL, bindErr = ddl.Bind(entry.DDL, bindings, true)
	if bindErr != nil {
		t.Fatal(bindErr)
	}
	before.Lock.Objects["queue"] = entry
	previous := withDump(fsys, before)
	if err := newEngine(a, previous).CheckSchemaLock(ctx); err != nil {
		t.Fatal(err)
	}

	// The new definition uses a literal topic, which happens to equal the
	// expansion of the old expression. The catalog does not retain that intent.
	execOK(t, a, "DROP TABLE queue SYNC")
	execOK(t, a, create)
	after, err := newEngine(a, previous).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Files) != 1 || string(after.Files[0].Content) != originalDDL ||
		after.Lock.Objects["queue"].DDL != originalLock {
		t.Fatal("expected identical visible catalog after DROP/CREATE")
	}
	if err := newEngine(a, previous).CheckSchemaLock(ctx); err != nil {
		t.Fatalf("expected old binding to pass equality despite replacement: %v", err)
	}
	t.Log("DROP/CREATE with identical DDL is invisible to catalog equality and old binding validation")

	// Complete serial history can detect the lifecycle event, but its concrete
	// CREATE contains no information about the original parameter expression.
	execOK(t, a, "SYSTEM FLUSH LOGS")
	logged := chtest.Strings(t, a, "SELECT query FROM system.query_log WHERE type = 'QueryFinish' AND is_initial_query = 1 AND current_database = '"+dbName(t, a)+"' AND query_kind IN ('Create', 'Drop') ORDER BY query_start_time_microseconds")
	if len(logged) != 3 {
		t.Fatalf("expected three lifecycle queries, got %d", len(logged))
	}
	scripts := make([]sqlfile.Script, 0, len(logged))
	for _, q := range logged {
		scripts = append(scripts, sqlfile.Script{Module: "m", Raw: q})
	}
	trace := sqlfile.History(scripts, nil)
	origin := trace["queue"]
	if origin == nil || origin.Definition.Script != 2 || len(origin.Placeholders()) != 0 {
		t.Fatal("expected the final origin to be the new concrete CREATE")
	}
	t.Log("existing History detects replacement; executed SQL does not recover old expressions")

	// A rename has no stable name-based binding target. Complete serial history
	// can identify it, but blindly applying every old name is incorrect.
	execOK(t, a, "RENAME TABLE queue TO queue_renamed")
	execOK(t, a, "SYSTEM FLUSH LOGS")
	rename := chtest.Strings(t, a, "SELECT query FROM system.query_log WHERE type = 'QueryFinish' AND is_initial_query = 1 AND current_database = '"+dbName(t, a)+"' AND query_kind = 'Rename' ORDER BY query_start_time_microseconds")
	if len(rename) != 1 {
		t.Fatalf("expected one rename query, got %d", len(rename))
	}
	scripts = append(scripts, sqlfile.Script{Module: "m", Raw: rename[0]})
	trace = sqlfile.History(scripts, nil)
	if o := trace["queue_renamed"]; o == nil || !o.Renamed || !trace.Gone("queue") {
		t.Fatal("expected history to follow the rename")
	}
	renamed, err := newEngine(a, previous).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := renamed.Lock.Objects["queue"]; exists || len(renamed.Files) != 1 ||
		renamed.Files[0].Object != "queue_renamed" {
		t.Fatal("unexpected renamed catalog")
	}
	t.Log("rename is visible as old name removed/new name added; complete history identifies the move")
}

// TestResearchIndependentLogCoverage demonstrates why observing a successful
// external command and flushing logs is not sufficient to prove trace completeness.
func TestResearchIndependentLogCoverage(t *testing.T) {
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single server experiment")
	}
	ctx := t.Context()
	a := chtest.Database(t, env)
	conn, err := a.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// SET is scoped to this physical connection. Restore logging before it is
	// returned to the pool. Never change a global server profile.
	for _, q := range []string{
		"SET log_queries = 0",
		"CREATE TABLE unlogged_probe (id UInt64) ENGINE = MergeTree ORDER BY id",
		"SET log_queries = 1",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("session query failed: %v", err)
		}
	}
	execOK(t, a, "CREATE TABLE logged_probe (id UInt64) ENGINE = MergeTree ORDER BY id")
	execOK(t, a, "SYSTEM FLUSH LOGS")
	d, err := testEngine(t, env, a, fstest.MapFS{"m/module.yaml": file("")}).Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 {
		t.Fatalf("expected both objects in the catalog, got %d", len(d.Files))
	}
	logged := chtest.Strings(t, a, "SELECT query FROM system.query_log WHERE type = 'QueryFinish' AND is_initial_query = 1 AND current_database = '"+dbName(t, a)+"' AND query_kind = 'Create' ORDER BY query_start_time_microseconds")
	if len(logged) != 1 || !strings.Contains(logged[0], "logged_probe") || strings.Contains(logged[0], "unlogged_probe") {
		t.Fatalf("expected only the logged CREATE, got %d rows", len(logged))
	}
	t.Log("catalog has two objects but successful CREATE trace contains only one: flush does not repair disabled query logging")
}
