// Package config reads modhouse.yaml (docs/spec/CONFIG.md) and turns it into modhouse
// options and a ClickHouse connection.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
)

// ErrInvalid wraps every error in the content of a config file.
var ErrInvalid = errcode.New("config_invalid", "invalid config")

// Config is the content of modhouse.yaml with defaults applied.
type Config struct {
	Connection Connection `yaml:"connection"`
	Topology   Topology   `yaml:"topology"`
	State      State      `yaml:"state"`
	ModulesDir string     `yaml:"modules_dir"`
	// BaseRef is the git ref of the base revision when a command gets no --base-ref.
	BaseRef         string            `yaml:"base_ref"`
	Naming          Naming            `yaml:"naming"`
	Layers          Layers            `yaml:"layers"`
	Rules           map[string]Rule   `yaml:"rules"`
	AllowRollback   bool              `yaml:"allow_rollback"`
	TestEnvironment bool              `yaml:"test_environment"`
	Vars            map[string]string `yaml:"vars"`
	Install         Install           `yaml:"install"`
	Adopt           Adopt             `yaml:"adopt"`
	Dump            Dump              `yaml:"dump"`
	Lock            Lock              `yaml:"lock"`
	Graph           Graph             `yaml:"graph"`

	// Path is the file the config was read from, "" when there was none.
	Path string `yaml:"-"`
}

// Connection is the connection section.
type Connection struct {
	DSN string `yaml:"dsn"`
	// Password is the password of a DSN that has none (a password a URL would have to
	// escape); a DSN with a password keeps it.
	Password string `yaml:"password"`
	// Settings are set on every query of modhouse: the session, its state writes and the
	// statements of user SQL (engine Topology.Settings).
	Settings    map[string]string `yaml:"settings"`
	DialTimeout Duration          `yaml:"dial_timeout"`
	HTTPURL     string            `yaml:"http_url"` //nolint:tagliatelle // spec name
}

// Topology is the topology section.
type Topology struct {
	Mode         string `yaml:"mode"` // single | cluster | replicated
	Cluster      string `yaml:"cluster"`
	DDLQueuePath string `yaml:"ddl_queue_path"`
}

// State names the state tables.
type State struct {
	Engine       string `yaml:"engine"`
	InsertQuorum *int   `yaml:"insert_quorum"` // nil: replicas of the versions table; 0: off
}

// Naming are the name patterns of rule naming (docs/spec/CONFIG.md): a built-in
// standard, overridden per kind, role or engine; an empty pattern drops one of the
// standard.
type Naming struct {
	Standard string            `yaml:"standard"`
	Kinds    map[string]string `yaml:"kinds"`
	Roles    map[string]string `yaml:"roles"`
	Engines  map[string]string `yaml:"engines"`
}

// Patterns are the patterns of the standard with the configured ones over them.
func (n Naming) Patterns() project.Naming {
	std := project.NamingStandards[n.Standard]
	over := func(base, own map[string]string) map[string]string {
		out := maps.Clone(base)
		if out == nil {
			out = map[string]string{}
		}
		for k, v := range own {
			if v == "" {
				delete(out, k)
			} else {
				out[k] = v
			}
		}

		return out
	}

	return project.Naming{
		Kinds: over(std.Kinds, n.Kinds), Roles: over(std.Roles, n.Roles), Engines: over(std.Engines, n.Engines),
	}
}

// check validates the standard, the keys and the patterns.
func (n Naming) check() []error {
	var errs []error
	if _, ok := project.NamingStandards[n.Standard]; n.Standard != "" && !ok {
		errs = append(errs, fmt.Errorf("%w: naming.standard: unknown standard %q (known: %s)", ErrInvalid,
			n.Standard, strings.Join(slices.Sorted(maps.Keys(project.NamingStandards)), ", ")))
	}
	for _, sec := range []struct {
		name  string
		m     map[string]string
		known []string
	}{{"kinds", n.Kinds, project.Kinds}, {"roles", n.Roles, project.Roles}, {"engines", n.Engines, nil}} {
		for _, k := range slices.Sorted(maps.Keys(sec.m)) {
			if sec.known != nil && !slices.Contains(sec.known, k) {
				errs = append(errs, fmt.Errorf("%w: naming.%s: unknown key %q (known: %s)", ErrInvalid, sec.name, k,
					strings.Join(sec.known, ", ")))
			}
			if _, err := path.Match(k, ""); sec.known == nil && err != nil {
				errs = append(errs, fmt.Errorf("%w: naming.%s: engine pattern %q: %w", ErrInvalid, sec.name, k, err))
			}
			if strings.Contains(sec.m[k], project.EngineVar) && (sec.name != "roles" || k != project.RoleStream) {
				errs = append(errs, fmt.Errorf("%w: naming.%s.%s: %s is allowed in roles.stream only", ErrInvalid,
					sec.name, k, project.EngineVar))
			}
			if _, err := path.Match(sec.m[k], ""); err != nil {
				errs = append(errs, fmt.Errorf("%w: naming.%s.%s: pattern %q: %w", ErrInvalid, sec.name, k, sec.m[k],
					err))
			}
		}
	}

	return errs
}

// Layers are the layers of rule layer_order (docs/spec/CONFIG.md): a built-in standard,
// its order, prefixes, reads, public layers and patterns of other databases replaced by the
// configured ones (prefixes and reads per layer).
type Layers struct {
	Standard       string              `yaml:"standard"`
	Order          []string            `yaml:"order"`
	Prefixes       map[string][]string `yaml:"prefixes"`
	Reads          map[string][]string `yaml:"reads"`
	Require        *bool               `yaml:"require"`
	Public         []string            `yaml:"public"`
	OtherDatabases map[string]string   `yaml:"other_databases"`
}

// Model returns the layers of the standard with the configured ones over them.
func (l Layers) Model() project.Layers {
	std := project.LayerStandards[l.Standard]
	m := project.Layers{
		Order: slices.Clone(std.Order), Prefixes: maps.Clone(std.Prefixes), Reads: maps.Clone(std.Reads),
		Require: std.Require, Public: slices.Clone(std.Public), OtherDatabases: maps.Clone(std.OtherDatabases),
	}
	if len(l.Order) > 0 {
		m.Order = slices.Clone(l.Order)
	}
	if l.Public != nil {
		m.Public = slices.Clone(l.Public)
	}
	if l.Require != nil {
		m.Require = *l.Require
	}
	over := func(base, own map[string][]string) map[string][]string {
		if base == nil && len(own) > 0 {
			base = map[string][]string{}
		}
		for k, v := range own {
			base[k] = slices.Clone(v)
		}

		return base
	}
	m.Prefixes, m.Reads = over(m.Prefixes, l.Prefixes), over(m.Reads, l.Reads)
	if len(l.OtherDatabases) > 0 && m.OtherDatabases == nil {
		m.OtherDatabases = map[string]string{}
	}
	maps.Copy(m.OtherDatabases, l.OtherDatabases)

	return m
}

// check validates the standard and that every layer named is in the order.
func (l Layers) check() []error {
	var errs []error
	if _, ok := project.LayerStandards[l.Standard]; l.Standard != "" && !ok {
		errs = append(errs, fmt.Errorf("%w: layers.standard: unknown standard %q (known: %s)", ErrInvalid,
			l.Standard, strings.Join(slices.Sorted(maps.Keys(project.LayerStandards)), ", ")))

		return errs
	}
	m := l.Model()
	if m.Empty() && (len(l.Prefixes)+len(l.Reads)+len(l.Public)+len(l.OtherDatabases) > 0 || l.Require != nil) {
		errs = append(errs, fmt.Errorf("%w: layers: set order or a standard", ErrInvalid))
	}
	errs = append(errs, checkOrder(m.Order)...)
	unknown := func(where, ly string) {
		if !m.Empty() && !m.Has(ly) {
			errs = append(errs, fmt.Errorf("%w: layers.%s: unknown layer %q (layers.order: %s)", ErrInvalid, where, ly,
				strings.Join(m.Order, ", ")))
		}
	}
	for _, ly := range slices.Sorted(maps.Keys(l.Prefixes)) {
		unknown("prefixes", ly)
	}
	for _, ly := range slices.Sorted(maps.Keys(l.Reads)) {
		unknown("reads", ly)
		for _, to := range l.Reads[ly] {
			unknown("reads."+ly, to)
		}
	}
	for _, ly := range l.Public {
		unknown("public", ly)
	}
	for _, p := range slices.Sorted(maps.Keys(l.OtherDatabases)) {
		if _, err := path.Match(p, ""); err != nil {
			errs = append(errs, fmt.Errorf("%w: layers.other_databases: pattern %q: %w", ErrInvalid, p, err))
		}
		unknown("other_databases."+p, l.OtherDatabases[p])
	}

	return errs
}

// Rule sets the level of a rule and its parameters: `name: warning` (the level only) or
// a mapping with level next to the parameters. CheckRules refuses a level or a
// parameter the rule does not have.
type Rule struct {
	Level  string         `yaml:"level"` // "" keeps the default level
	Params map[string]any `yaml:",inline"`
}

// UnmarshalYAML reads the short form (a scalar: the level) and the full form.
func (r *Rule) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		r.Level = n.Value

		return nil
	}
	type plain Rule

	return n.Decode((*plain)(r))
}

// Install is the install section.
type Install struct {
	// Parallel is how many schema objects of one level a fresh install creates at a
	// time; 0 keeps the default (engine.DefaultParallel).
	Parallel int `yaml:"parallel"`
}

// Adopt is the adopt section.
type Adopt struct {
	Preconditions []Precondition `yaml:"preconditions"`
}

// Precondition is a query that must return true before adopt.
type Precondition struct {
	Name  string `yaml:"name"`
	Query string `yaml:"query"`
}

// Dump is the dump section.
type Dump struct {
	DatabaseVar    string `yaml:"database_var"`
	ReplicatedArgs string `yaml:"replicated_args"`
	// Exclude are names or path.Match patterns of objects of the database that belong to
	// another tool (the journal of an external migrator).
	Exclude     []string `yaml:"exclude"`
	InitialData []string `yaml:"initial_data"`
}

// Graph is the graph section.
type Graph struct {
	PassiveEngines   []string `yaml:"passive_engines"`
	StreamingEngines []string `yaml:"streaming_engines"`
}

// Lock is the lock section.
type Lock struct {
	Enabled          LockEnabled `yaml:"enabled"`
	TTL              Duration    `yaml:"ttl"`
	Timeout          Duration    `yaml:"timeout"`
	KeeperPathPrefix string      `yaml:"keeper_path_prefix"`
}

// LockEnabled is "true" (default) or "false".
type LockEnabled string

// The values of topology.mode and lock.enabled.
const (
	ModeSingle     = "single"
	ModeCluster    = "cluster"
	ModeReplicated = "replicated"

	LockTrue  LockEnabled = "true"
	LockFalse LockEnabled = "false"
)

// UnmarshalYAML accepts a boolean, also as a string (a value from env).
func (l *LockEnabled) UnmarshalYAML(n *yaml.Node) error {
	b, err := strconv.ParseBool(n.Value)
	if err != nil {
		return fmt.Errorf("%w: line %d: lock.enabled must be true or false, got %q", ErrInvalid, n.Line, n.Value)
	}
	*l = LockEnabled(strconv.FormatBool(b))

	return nil
}

// Duration is a time.Duration written as "5s", "1h".
type Duration time.Duration

// UnmarshalYAML parses a Go duration.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("%w: line %d: invalid duration %q", ErrInvalid, n.Line, n.Value)
	}
	*d = Duration(v)

	return nil
}

// Lookup returns the value of an environment variable and whether it is set.
type Lookup func(name string) (string, bool)

// Default returns the configuration used without a file.
func Default() *Config {
	return &Config{ModulesDir: "modules", Topology: Topology{Mode: ModeSingle}, Lock: Lock{Enabled: LockTrue}}
}

// Load reads the config file at path, expanding ${VAR} from lookup (os.LookupEnv when
// nil). A missing file is not an error when optional is true; the defaults are
// returned.
func Load(path string, optional bool, lookup Lookup) (*Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && optional {
		return Default(), nil
	}
	if err != nil {
		return nil, errcode.Wrap("config_invalid", err)
	}
	c, err := Parse(data, lookup)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.Path = path

	return c, nil
}

// Parse reads the content of a config file.
func Parse(data []byte, lookup Lookup) (*Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	c := Default()
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(doc.Content) == 0 {
		return c, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: the top level must be a mapping", ErrInvalid)
	}
	if err := expand(root, envsub.Lookup(lookup)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	var content []*yaml.Node // without the x-* keys, which modhouse ignores
	for i := 0; i+1 < len(root.Content); i += 2 {
		if strings.HasPrefix(root.Content[i].Value, "x-") {
			continue
		}
		content = append(content, root.Content[i], root.Content[i+1])
	}
	root.Content = content
	// Node.Decode cannot reject unknown fields; decode the re-encoded document.
	clean, err := yaml.Marshal(root)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(clean))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := c.check(); err != nil {
		return nil, err
	}

	return c, nil
}

// expand substitutes ${VAR} in every scalar value (not in keys). A value that became a
// boolean or a number loses its string tag, so that "${ALLOW}" fills a bool field.
func expand(n *yaml.Node, lookup envsub.Lookup) error {
	switch n.Kind {
	case yaml.ScalarNode:
		v, err := envsub.Expand(n.Value, lookup)
		if err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		if v != n.Value {
			n.Value, n.Tag, n.Style = v, "", 0
			if n.ShortTag() == "!!null" {
				n.Tag = "!!str"
			}
		}
	case yaml.MappingNode:
		var errs []error
		for i := 0; i+1 < len(n.Content); i += 2 {
			errs = append(errs, expand(n.Content[i+1], lookup))
		}

		return errors.Join(errs...)
	case yaml.SequenceNode, yaml.DocumentNode:
		var errs []error
		for _, c := range n.Content {
			errs = append(errs, expand(c, lookup))
		}

		return errors.Join(errs...)
	case yaml.AliasNode:
	}

	return nil
}

func (c *Config) check() error {
	var errs []error
	switch c.Topology.Mode {
	case ModeSingle:
	case ModeCluster, ModeReplicated:
		if c.Topology.Cluster == "" {
			errs = append(errs, fmt.Errorf("%w: topology.cluster is required in %s mode", ErrInvalid, c.Topology.Mode))
		}
	default:
		errs = append(errs, fmt.Errorf("%w: topology.mode must be single, cluster or replicated, got %q", ErrInvalid,
			c.Topology.Mode))
	}
	errs = append(errs, c.Naming.check()...)
	errs = append(errs, c.Layers.check()...)
	for _, p := range c.Dump.Exclude {
		if _, err := path.Match(p, ""); err != nil || p == "" || p == "*" {
			errs = append(errs, fmt.Errorf("%w: dump.exclude: %q is no pattern of names, or matches every object",
				ErrInvalid, p))
		}
	}
	errs = append(errs, c.Dump.checkInitialData()...)
	for name := range c.Vars {
		if !envsub.ValidName(name) {
			errs = append(errs, fmt.Errorf("%w: vars: invalid variable name %q (want %s)", ErrInvalid,
				name, envsub.NameRule))
		}
	}
	if c.Install.Parallel < 0 {
		errs = append(errs, fmt.Errorf("%w: install.parallel: %d, want 1 or more (0: the default)", ErrInvalid,
			c.Install.Parallel))
	}
	for i, p := range c.Adopt.Preconditions {
		if p.Name == "" || p.Query == "" {
			errs = append(errs, fmt.Errorf("%w: adopt.preconditions[%d]: name and query are required", ErrInvalid, i))
		}
	}

	return errors.Join(errs...)
}

// checkOrder refuses a layer named twice and one that cannot name a folder of schema/
// (a folder named like a layer gives its layer).
func checkOrder(order []string) []error {
	var errs []error
	for i, ly := range order {
		if slices.Contains(order[:i], ly) {
			errs = append(errs, fmt.Errorf("%w: layers.order: %q twice", ErrInvalid, ly))
		}
		if why := project.NotFileName(ly); why != "" {
			errs = append(errs, fmt.Errorf("%w: layers.order: %q cannot name a folder of schema/: %s", ErrInvalid,
				ly, why))
		}
	}

	return errs
}

// BuiltinRules are the names of the rules a project may set: the static rules, the
// database-level module_dependencies (run by `modhouse test`).
var BuiltinRules = builtinRules()

func builtinRules() []string {
	var out []string
	for _, r := range rules.All() {
		out = append(out, r.Name())
	}

	return append(out, project.RuleModuleDependencies)
}

// CheckRules reports project errors named in rules:, rules that are not built in,
// levels and parameters a rule does not have or of the wrong type (a typo such as
// `enable: false` would leave the rule on).
func (c *Config) CheckRules() error {
	params := make(map[string]map[string]rules.ParamKind)
	choices := make(map[string]map[string][]string)
	for _, r := range rules.All() {
		if p, ok := r.(rules.Parametrised); ok {
			params[r.Name()] = p.Params()
		}
		if ch, ok := r.(rules.Choices); ok {
			choices[r.Name()] = ch.Choices()
		}
	}
	var fixed, unknown, bad []string
	for _, name := range slices.Sorted(maps.Keys(c.Rules)) {
		r := c.Rules[name]
		switch {
		case rules.IsProjectError(name):
			fixed = append(fixed, name)

			continue
		case !slices.Contains(BuiltinRules, name):
			unknown = append(unknown, name)

			continue
		}
		if r.Level != "" && !slices.Contains(rules.Levels, rules.Level(r.Level)) {
			bad = append(bad, fmt.Sprintf("%s.level %q (want error, warning or disabled)", name, r.Level))
		}
		bad = append(bad, badParams(name, r.Params, params[name], choices[name])...)
	}
	var errs []error
	if len(fixed) > 0 {
		errs = append(errs, fmt.Errorf("%w: rules: %s: a project error, always checked, has no settings",
			ErrInvalid, strings.Join(fixed, ", ")))
	}
	if len(unknown) > 0 {
		errs = append(errs, fmt.Errorf("%w: unknown rules: %s", ErrInvalid, strings.Join(unknown, ", ")))
	}
	if len(bad) > 0 {
		errs = append(errs, fmt.Errorf("%w: rules: %s", ErrInvalid, strings.Join(bad, ", ")))
	}

	return errors.Join(errs...)
}

// badParams lists the parameters of a rule that it does not have, or of the wrong kind
// or value.
func badParams(
	name string, set map[string]any, kinds map[string]rules.ParamKind, choices map[string][]string,
) []string {
	var bad []string
	for _, k := range slices.Sorted(maps.Keys(set)) {
		kind, ok := kinds[k]
		switch {
		case k == "enabled":
			bad = append(bad, name+".enabled (replaced by level: error, warning or disabled)")
		case !ok:
			bad = append(bad, name+"."+k+" (unknown)")
		case !kind.Accepts(set[k]):
			bad = append(bad, fmt.Sprintf("%s.%s (want %s)", name, k, kind))
		case choices[k] != nil && !slices.Contains(choices[k], fmt.Sprint(set[k])):
			bad = append(bad, fmt.Sprintf("%s.%s %q (want %s)", name, k, fmt.Sprint(set[k]),
				strings.Join(choices[k], " or ")))
		}
	}

	return bad
}

// ApplyEnv applies the MODHOUSE_* overrides (MODHOUSE_DSN, MODHOUSE_MODULES_DIR,
// MODHOUSE_BASE_REF).
func (c *Config) ApplyEnv(lookup Lookup) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if v, ok := lookup("MODHOUSE_DSN"); ok && v != "" {
		c.SetDSN(v)
	}
	if v, ok := lookup("MODHOUSE_MODULES_DIR"); ok && v != "" {
		c.SetModulesDir(v)
	}
	if v, ok := lookup("MODHOUSE_BASE_REF"); ok && v != "" {
		c.BaseRef = v
	}
}

// SetDSN replaces the connection target by a DSN; other connection settings are kept.
func (c *Config) SetDSN(dsn string) {
	c.Connection.DSN = dsn
}

// SetModulesDir sets modules_dir given relative to the working directory.
func (c *Config) SetModulesDir(dir string) {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	c.ModulesDir = dir
}

// ModulesPath returns modules_dir; a relative path in the file is relative to the
// directory of the file.
func (c *Config) ModulesPath() string {
	if filepath.IsAbs(c.ModulesDir) || c.Path == "" {
		return c.ModulesDir
	}

	return filepath.Join(filepath.Dir(c.Path), c.ModulesDir)
}

// checkInitialData checks the explicit allowlist, not the presence of schema files:
// a project must be able to configure it before its first live dump.
func (d Dump) checkInitialData() []error {
	var errs []error
	seen := make(map[string]bool)
	for _, name := range d.InitialData {
		if project.NotFileName(name) != "" || strings.ContainsAny(name, "*?[]") || seen[name] {
			errs = append(errs, fmt.Errorf("%w: dump.initial_data: invalid or repeated table name %q",
				ErrInvalid, name))
		}
		seen[name] = true
		for _, pattern := range d.Exclude {
			if ok, _ := path.Match(pattern, name); ok {
				errs = append(errs, fmt.Errorf("%w: dump.initial_data: %q also matches dump.exclude", ErrInvalid, name))
			}
		}
	}
	return errs
}
