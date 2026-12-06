//go:build integration

package engine_test

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestPortableDump (docs/spec/CLI.md, "schema dump", --portable): a database made by
// another tool, dumped with no history. The password the server hides and the address of
// a broker become variables named after the object and the place (a password required,
// an address with its value), the database of a local dictionary the database variable,
// a cluster a dependency, an engine the dump does not know an object to check; no file
// holds '[HIDDEN]'. A plain install of the module into another database with the values
// of that environment gives the same objects, and the dictionary loads there with its
// password (dictGet).
func TestPortableDump(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("one server is enough: the classification does not depend on the topology")
	}
	ctx := t.Context()
	src := chtest.Database(t, env)
	db := dbName(t, src)
	for _, s := range []string{
		"CREATE TABLE countries (id UInt64, name String) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO countries VALUES (1, 'fr')",
		"CREATE DICTIONARY dict_countries (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(USER 'default' " +
			"PASSWORD 'modhouse' DB '" + db + "' TABLE 'countries')) LIFETIME(0) LAYOUT(FLAT())",
		"CREATE TABLE events_queue (s String) ENGINE = Kafka SETTINGS kafka_broker_list = 'kafka:9092', " +
			"kafka_topic_list = 'events', kafka_group_name = 'g', kafka_format = 'JSONEachRow', " +
			"kafka_sasl_mechanism = 'PLAIN', kafka_sasl_username = 'u', kafka_sasl_password = 'secret', " +
			"kafka_security_protocol = 'sasl_plaintext'",
		"CREATE TABLE countries_all (id UInt64, name String) ENGINE = Distributed('default', '" + db +
			"', 'countries')",
		"CREATE TABLE kv (k UInt64, v String) ENGINE = EmbeddedRocksDB PRIMARY KEY k",
	} {
		execOK(t, src, s)
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	vars := engine.Vars{"CH_DB": db}
	newEngine := func(conn *sql.DB, fsys fstest.MapFS, vars engine.Vars) *engine.Engine {
		return testEngine(t, env, conn, fsys, engine.WithVars(vars), engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}))
	}
	d, err := newEngine(src, fsys, vars).Dump(ctx, "m", engine.Portable())
	if err != nil {
		t.Fatal(err)
	}
	p := d.Portable
	got := make([]string, 0, len(p.Variables))
	for _, v := range p.Variables {
		got = append(got, v.Name+"="+v.Value+map[bool]string{true: " required"}[v.Required])
	}
	want := []string{
		"DICT_COUNTRIES_SOURCE_PASSWORD= required", "EVENTS_QUEUE_KAFKA_BROKER_LIST=kafka:9092",
		"EVENTS_QUEUE_KAFKA_SASL_PASSWORD= required",
	}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("variables %q, want %q", got, want)
	}
	if len(p.Unclassified) != 1 || p.Unclassified[0].Object != "kv" {
		t.Errorf("to check by hand %+v", p.Unclassified)
	}
	if len(p.Dependencies) != 1 || p.Dependencies[0].Kind != "cluster" || p.Dependencies[0].Name != "default" {
		t.Errorf("dependencies %+v", p.Dependencies)
	}
	for _, f := range d.Files {
		if c := string(f.Content); strings.Contains(c, "[HIDDEN]") || strings.Contains(c, db) {
			t.Errorf("%s holds a hidden value or the dumped database:\n%s", f.Path, c)
		}
	}

	// Another environment: its database, the password, the broker.
	target := chtest.Database(t, env)
	tvars := engine.Vars{
		"CH_DB": dbName(t, target), "DICT_COUNTRIES_SOURCE_PASSWORD": "modhouse",
		"EVENTS_QUEUE_KAFKA_BROKER_LIST": "kafka:9092", "EVENTS_QUEUE_KAFKA_SASL_PASSWORD": "secret",
	}
	module := withDump(fsys, d)
	if _, err := newEngine(target, module, tvars).Install(ctx); err != nil {
		t.Fatalf("install of the portable dump: %v", err)
	}
	if rep, err := engine.Diff(ctx, src, target); err != nil || !rep.OK() {
		t.Errorf("the source and the installed dump differ: %+v %v", rep, err)
	}
	execOK(t, target, "INSERT INTO countries VALUES (1, 'fr')")
	// A server that loads dictionaries at CREATE (config eager) loaded it empty.
	execOK(t, target, "SYSTEM RELOAD DICTIONARY dict_countries")
	if name := chtest.Strings(t, target, "SELECT dictGet('"+dbName(t, target)+".dict_countries', 'name', toUInt64(1))"); len(name) != 1 || name[0] != "fr" {
		t.Errorf("dictGet in the installed dump: %q", name)
	}
}
