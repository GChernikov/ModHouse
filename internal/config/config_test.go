package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/project"
)

func env(m map[string]string) config.Lookup {
	return func(name string) (string, bool) {
		v, ok := m[name]

		return v, ok
	}
}

func TestParseExpandsEnv(t *testing.T) {
	data := `
connection:
  dsn: "clickhouse://${CH_USER}@${CH_HOST}:9000/db"
  password: "$${literal}"
  settings: {max_execution_time: "${TRICKY}"}
  dial_timeout: 3s
topology: {mode: cluster, cluster: "{cluster}"}
state: {insert_quorum: 2}
allow_rollback: "${ALLOW}"
test_environment: ${TEST_ENV}
vars:
  KAFKA_GROUP_PREFIX: "${EMPTY}"
  PORT: "${PORT}"
lock: {enabled: "${LOCK}", timeout: 10m}
install: {parallel: "${PAR}"}
policies:
  - {match: {kind: [table], engine: ["*MergeTree"]}, tags: [storage]}
  - {match: {folder: [kafka]}, tags: [external]}
x-wrapper:
  url: "${CH_HOST}"
`
	c, err := config.Parse([]byte(data), env(map[string]string{
		"CH_HOST": "ch-1", "CH_USER": "u", "ALLOW": "true", "TEST_ENV": "false", "EMPTY": "", "PORT": "9000",
		"LOCK": "false", "TRICKY": "a: b #c", "PAR": "2",
	}))
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case c.Connection.DSN != "clickhouse://u@ch-1:9000/db", c.Connection.Password != "${literal}":
		t.Fatalf("connection %+v", c.Connection)
	case !c.AllowRollback, c.TestEnvironment:
		t.Fatalf("allow_rollback %t test_environment %t", c.AllowRollback, c.TestEnvironment)
	case c.Vars["KAFKA_GROUP_PREFIX"] != "" || c.Vars["PORT"] != "9000":
		t.Fatalf("vars %v", c.Vars)
	case c.Lock.Enabled != "false" || time.Duration(c.Lock.Timeout) != 10*time.Minute:
		t.Fatalf("lock %+v", c.Lock)
	case time.Duration(c.Connection.DialTimeout) != 3*time.Second:
		t.Fatalf("dial timeout %v", c.Connection.DialTimeout)
	case c.Install.Parallel != 2:
		t.Fatalf("install.parallel %d", c.Install.Parallel)
	case c.ModulesDir != "modules":
		t.Fatalf("modules_dir default %q", c.ModulesDir)
	}
	if v := c.Connection.Settings["max_execution_time"]; v != "a: b #c" {
		t.Fatalf("value with YAML syntax: %q", v)
	}
	if p := c.Policies[0]; p.Match.Engine[0] != "*MergeTree" || p.Tags[0] != "storage" ||
		c.Policies[1].Match.Folder[0] != "kafka" || *c.State.InsertQuorum != 2 {
		t.Fatalf("policies %+v state %+v", c.Policies, c.State)
	}
}

func TestParseErrors(t *testing.T) {
	for name, tc := range map[string]struct{ data, want string }{
		"undefined env":      {"connection: {user: '${NOPE}'}", "NOPE"},
		"unknown key":        {"connnection: {}", "connnection"},
		"unknown nested key": {"lock: {enabeld: true}", "enabeld"},
		"cluster without name": {
			"topology: {mode: cluster}", "topology.cluster",
		},
		"bad mode":   {"topology: {mode: sharded}", "single, cluster or replicated"},
		"no cluster": {"topology: {mode: replicated}", "topology.cluster is required in replicated mode"},
		"placement": {
			"topology: {mode: replicated, cluster: c}\npolicies: [{match: {kind: [rmv]}, replicas: one}]",
			"every object of a Replicated database is on every replica",
		},
		"placement per shard": {
			"topology: {mode: replicated, cluster: c}\npolicies: [{match: {kind: [rmv]}, replicas: one_per_shard}]",
			"every object of a Replicated database is on every replica",
		},
		"bad lock":        {"lock: {enabled: sometimes}", "auto, true or false"},
		"bad duration":    {"lock: {ttl: 5}", "invalid duration"},
		"bad var":         {"vars: {lower: x}", "lower"},
		"module sets":     {"module_sets: {all: [a]}", "module_sets"},
		"parallel":        {"install: {parallel: -1}", "install.parallel"},
		"hosts":           {"connection: {hosts: [h]}", "hosts"},
		"bad replicas":    {"policies: [{match: {kind: [rmv]}, replicas: two}]", "replicas"},
		"bad kind":        {"policies: [{match: {kind: [source]}, tags: [x]}]", `unknown kind "source"`},
		"bad engine":      {"policies: [{match: {engine: ['[']}, tags: [x]}]", "engine pattern"},
		"allow typo":      {"policies: [{match: {kind: [view]}, allow: [on_clustr]}]", `allow: unknown rule "on_clustr"`},
		"allow error":     {"policies: [{match: {kind: [view]}, allow: [no_set]}]", "no_set is a project error"},
		"exempt":          {"policies: [{match: {kind: [view]}, exempt: [on_cluster]}]", "exempt"},
		"naming standard": {"naming: {standard: acme}", `unknown standard "acme"`},
		"naming kind":     {"naming: {kinds: {source: 's_*'}}", `naming.kinds: unknown key "source"`},
		"naming role":     {"naming: {roles: {sink: 's_*'}}", `naming.roles: unknown key "sink"`},
		"naming pattern":  {"naming: {engines: {Kafka: '['}}", "naming.engines.Kafka"},
		"naming flat":     {"naming: {view: 'v_*'}", "view"},
		"naming engine var": {
			"naming: {kinds: {table: '{engine}_*'}}", "{engine} is allowed in roles.stream only",
		},
		"naming engine var of a role": {
			"naming: {roles: {raw: '{engine}_*'}}", "{engine} is allowed in roles.stream only",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := config.Parse([]byte(tc.data), env(nil))
			if !errors.Is(err, config.ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestLoadPathsAndEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "modhouse.yaml")
	if err := os.WriteFile(path, []byte("modules_dir: dwh\nrules: {idempotent_ddl: disabled, "+
		"hidden_secret: {level: warning}, module_visibility: disabled}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path, false, env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.ModulesPath(); got != filepath.Join(dir, "dwh") {
		t.Fatalf("modules path %q", got)
	}
	if err := c.CheckRules(); err != nil {
		t.Fatal(err)
	}
	if c.Rules["idempotent_ddl"].Level != "disabled" || c.Rules["hidden_secret"].Level != "warning" {
		t.Fatalf("levels %+v", c.Rules)
	}
	// Not off: YAML 1.1 tools read it as false.
	c.Rules["idempotent_ddl"] = config.Rule{Level: "off"}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), `idempotent_ddl.level "off"`) {
		t.Fatalf("level off accepted: %v", err)
	}
	c.Rules["idempotent_ddl"] = config.Rule{Params: map[string]any{"enabled": false}}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), "replaced by level") {
		t.Fatalf("enabled accepted: %v", err)
	}
	delete(c.Rules, "idempotent_ddl")
	c.Rules["mine"] = config.Rule{}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), "mine") {
		t.Fatalf("unknown rule accepted: %v", err)
	}
	delete(c.Rules, "mine")
	// A project error has no settings: turning it off is refused.
	c.Rules["section_markers"] = config.Rule{Level: "disabled"}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), "a project error") {
		t.Fatalf("project error turned off: %v", err)
	}
	delete(c.Rules, "section_markers")
	// A key other than level under a built-in rule: a typo would leave it on.
	c.Rules["idempotent_ddl"] = config.Rule{Params: map[string]any{"enable": false}}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), "idempotent_ddl.enable") {
		t.Fatalf("unknown key under a built-in rule accepted: %v", err)
	}
	c.Rules["idempotent_ddl"] = config.Rule{}
	// Parameters of a model check: known and typed.
	c.Rules["naming"] = config.Rule{Level: "error", Params: map[string]any{"forbidden": []any{"tmp_*"}}}
	if err := c.CheckRules(); err != nil {
		t.Fatal(err)
	}
	c.Rules["naming"] = config.Rule{Params: map[string]any{"forbidden": "tmp_", "suffix": []any{"_old"}}}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), "naming.forbidden (want a list") ||
		!strings.Contains(err.Error(), "naming.suffix (unknown)") {
		t.Fatalf("bad parameters accepted: %v", err)
	}
	delete(c.Rules, "naming")
	c.Rules["single_writer"] = config.Rule{Params: map[string]any{"scope": "rwa"}}
	if err := c.CheckRules(); err == nil || !strings.Contains(err.Error(), `single_writer.scope "rwa" (want all or raw)`) {
		t.Fatalf("bad scope accepted: %v", err)
	}
	delete(c.Rules, "single_writer")

	c.ApplyEnv(env(map[string]string{"MODHOUSE_DSN": "clickhouse://x:9000/db", "MODHOUSE_MODULES_DIR": "m"}))
	cwd, _ := os.Getwd()
	if c.Connection.DSN != "clickhouse://x:9000/db" || c.ModulesPath() != filepath.Join(cwd, "m") {
		t.Fatalf("env overrides: %q %q", c.Connection.DSN, c.ModulesPath())
	}
	o, err := c.Connection.ClickHouseOptions("scratch")
	if err != nil || o.Auth.Database != "scratch" || o.DialTimeout != config.DefaultDialTimeout {
		t.Fatalf("driver options %+v, %v", o, err)
	}

	if _, err := config.Load(filepath.Join(dir, "missing.yaml"), false, nil); err == nil {
		t.Fatal("missing required file accepted")
	}
	d, err := config.Load(filepath.Join(dir, "missing.yaml"), true, nil)
	if err != nil || d.Path != "" {
		t.Fatalf("optional missing file: %+v, %v", d, err)
	}
	if _, err := d.Connection.ClickHouseOptions(""); !errors.Is(err, config.ErrNoConnection) {
		t.Fatalf("want ErrNoConnection, got %v", err)
	}
}

// The error of a DSN that is not a URL is config_invalid and does not repeat it: url.Parse
// quotes the whole URL, the password included.
// connection.password is the password of a DSN without one; a DSN with a password, an
// empty one included, keeps it (flags > environment > file).
func TestPasswordOfDSN(t *testing.T) {
	for dsn, want := range map[string]string{
		"clickhouse://u@h:9000/db":       "file",
		"clickhouse://h:9000/db":         "file",
		"clickhouse://u:url@h:9000/db":   "url",
		"clickhouse://u:@h:9000/db":      "",
		"clickhouse://u:a%40b@h:9000/db": "a@b",
	} {
		o, err := (&config.Connection{DSN: dsn, Password: "file"}).ClickHouseOptions("")
		if err != nil || o.Auth.Password != want {
			t.Errorf("%s: password %q, %v; want %q", dsn, o.Auth.Password, err, want)
		}
	}
}

// Placements of one replica are accepted on a cluster; on every replica in replicated
// mode. {engine} is accepted in roles.stream.
func TestAccepted(t *testing.T) {
	for _, data := range []string{
		"naming: {roles: {stream: '{engine}_*'}}",
		"topology: {mode: cluster, cluster: c}\npolicies: [{match: {kind: [rmv]}, replicas: one}]",
		"topology: {mode: cluster, cluster: c}\npolicies: [{match: {kind: [rmv]}, replicas: one_per_shard}]",
		"topology: {mode: replicated, cluster: c}\npolicies: [{match: {kind: [rmv]}, replicas: all}]",
	} {
		if _, err := config.Parse([]byte(data), env(nil)); err != nil {
			t.Errorf("%s: %v", data, err)
		}
	}
}

// connection.settings are added to the settings of the DSN, and win over them.
func TestSettingsMergedIntoDSN(t *testing.T) {
	for dsn, want := range map[string]map[string]string{
		"clickhouse://h:9000/db":                          {"a": "1"},
		"clickhouse://h:9000/db?max_execution_time=5&b=2": {"a": "1", "b": "3", "max_execution_time": "5"},
	} {
		c := &config.Connection{DSN: dsn, Settings: map[string]string{"a": "1"}}
		if strings.Contains(dsn, "b=2") {
			c.Settings["b"] = "3"
		}
		o, err := c.ClickHouseOptions("")
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for k, v := range o.Settings {
			got[k] = fmt.Sprint(v)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: settings %v, want %v", dsn, got, want)
		}
	}
}

func TestDSNErrorHidesPassword(t *testing.T) {
	for _, dsn := range []string{
		"clickhouse://u:s3cret@h:bad/db",
		"clickhouse://u:s3cret%zz@h:9000/db",
		"clickhouse://u:s3cret@h:9000/db?dial_timeout=x",
		"clickhouse://u:s3cret@[h:9000/db",
		"u:s3cret@h:9000",
		"clickhouse://u:s3cret",          // no host: the password read as a port
		"clickhouse://u:s3cret/x@h:9000", // a / of the password not percent-encoded
	} {
		_, err := (&config.Connection{DSN: dsn}).ClickHouseOptions("")
		if !errors.Is(err, config.ErrInvalid) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", dsn, err)
		}
	}
}

// A DSN over HTTP or HTTPS, in any spelling, is refused before connecting: the driver
// reports no failure of ON CLUSTER on another host over HTTP.
func TestHTTPDSNRefused(t *testing.T) {
	for _, dsn := range []string{
		"http://default:x@localhost:8123/db",
		"https://default:x@localhost:8443/db?secure=true",
		"HTTP://localhost:8123/db",
		"Https://localhost:8443/db?secure=true",
	} {
		c := config.Connection{DSN: dsn}
		if err := c.CheckDSN(); !errors.Is(err, config.ErrHTTPDSN) || !errors.Is(err, config.ErrInvalid) {
			t.Errorf("%s: CheckDSN %v", dsn, err)
		}
		if _, err := c.ClickHouseOptions(""); !errors.Is(err, config.ErrHTTPDSN) {
			t.Errorf("%s: ClickHouseOptions %v", dsn, err)
		}
	}
	for _, dsn := range []string{"clickhouse://localhost:9000/db", "tcp://localhost:9000/db", "localhost:9000", ""} {
		if err := (&config.Connection{DSN: dsn}).CheckDSN(); err != nil {
			t.Errorf("%s: %v", dsn, err)
		}
	}
}

// TestOptionsCarryPolicies: policies of the config reach the engine; an allowed rule is
// not applied to the files of the objects the policy matches, and only to them.
func TestOptionsCarryPolicies(t *testing.T) {
	fsys := fstest.MapFS{
		"core/schema/t.sql": &fstest.MapFile{Data: []byte("CREATE TABLE t (a UInt8) ENGINE = Memory")},
		"core/schema/m.sql": &fstest.MapFile{Data: []byte("CREATE TABLE m (a UInt8) ENGINE = MergeTree ORDER BY a")},
	}
	violations := func(yaml string) []string {
		t.Helper()
		c, err := config.Parse([]byte(yaml), env(nil))
		if err != nil {
			t.Fatal(err)
		}
		eng, err := engine.New(nil, fsys, c.Options()...)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := eng.Lint(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range rep.Violations {
			if v.Rule == "idempotent_ddl" {
				out = append(out, v.Path)
			}
		}

		return out
	}
	if got := violations("connection: {dsn: x}\n"); strings.Join(got, " ") != "core/schema/m.sql core/schema/t.sql" {
		t.Fatalf("without the policy: %v", got)
	}
	got := violations("connection: {dsn: x}\npolicies:\n  - match: {engine: [Memory]}\n    allow: [idempotent_ddl]\n")
	if strings.Join(got, " ") != "core/schema/m.sql" {
		t.Fatalf("with the policy: %v", got)
	}
}

// The layers: a standard with its order, prefixes and reads overridden per layer, the
// layers named checked against the order.
func TestLayers(t *testing.T) {
	c, err := config.Parse([]byte(`
layers:
  standard: recommended
  prefixes: {core: [fact_]}
  reads: {mart: [core, mart]}
  external: {"shared.*": raw}
  require: true
`), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	got := c.Layers.Model()
	want := project.Layers{
		Order: []string{"source", "raw", "staging", "core", "mart"},
		Prefixes: map[string][]string{
			"raw": {"raw_"}, "staging": {"stg_"}, "core": {"fact_"}, "mart": {"mart_"},
		},
		Reads:    map[string][]string{"mart": {"core", "mart"}},
		Require:  true,
		Public:   []string{"mart"},
		External: map[string]string{"shared.*": "raw"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if !slices.Equal(project.LayerStandards["recommended"].Prefixes["core"], []string{"fct_", "dim_"}) {
		t.Fatal("the standard was changed by an override")
	}
	if !got.MayRead("core", "raw") || got.MayRead("mart", "raw") || got.MayRead("raw", "core") {
		t.Fatal("reads")
	}
	for doc, want := range map[string]string{
		"layers: {standard: medallion}":                   `unknown standard "medallion"`,
		"layers: {order: [a, b], reads: {a: [c]}}":        `layers.reads.a: unknown layer "c"`,
		"layers: {order: [a, a]}":                         `"a" twice`,
		"layers: {prefixes: {a: [a_]}}":                   "set order or a standard",
		"layers: {standard: recommended, public: [gold]}": `layers.public: unknown layer "gold"`,
	} {
		if _, err := config.Parse([]byte(doc), env(nil)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", doc, err)
		}
	}
}

// The patterns of naming: the standard, overridden and dropped per key, extended by
// engines of other brokers.
func TestNamingPatterns(t *testing.T) {
	c, err := config.Parse([]byte(`
naming:
  standard: recommended
  kinds: {view: "vw_*", dict: ""}
  engines: {RabbitMQ: "rmq_*"}
`), env(nil))
	if err != nil {
		t.Fatal(err)
	}
	got := c.Naming.Patterns()
	want := project.Naming{
		Kinds:   map[string]string{"view": "vw_*", "mv": "mv_*", "rmv": "rmv_*"},
		Roles:   map[string]string{"stream": "{engine}_*", "raw": "raw_*"},
		Engines: map[string]string{"RabbitMQ": "rmq_*"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if !(config.Naming{}).Patterns().Empty() {
		t.Fatal("no naming gives patterns")
	}
	if project.NamingStandards["recommended"].Kinds["dict"] != "dict_*" {
		t.Fatal("the standard was changed by an override")
	}
	if c, err := config.Parse([]byte("naming: {standard: recommended}"), env(nil)); err != nil ||
		c.Naming.Patterns().Roles["stream"] != "{engine}_*" {
		t.Fatalf("recommended: %v", err)
	}
}
