// Package config reads modhouse.yaml (docs/spec/CONFIG.md) and turns it into modhouse
// options and a ClickHouse connection. Wrappers use it to read their own x-* settings.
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
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
)

// ErrInvalid wraps every error in the content of a config file.
var ErrInvalid = errors.New("invalid config")

// Config is the content of modhouse.yaml with defaults applied.
type Config struct {
	Connection      Connection          `yaml:"connection"`
	Topology        Topology            `yaml:"topology"`
	State           State               `yaml:"state"`
	ModulesDir      string              `yaml:"modules_dir"`
	Policies        []Policy            `yaml:"policies"`
	Groups          map[string]Group    `yaml:"groups"`
	Naming          map[string]string   `yaml:"naming"`
	Rules           map[string]Rule     `yaml:"rules"`
	ModuleSets      map[string][]string `yaml:"module_sets"` // v0.2: refused when set
	AllowRollback   bool                `yaml:"allow_rollback"`
	TestEnvironment bool                `yaml:"test_environment"`
	Vars            map[string]string   `yaml:"vars"`
	Adopt           Adopt               `yaml:"adopt"`
	Verify          Verify              `yaml:"verify"`
	Dump            Dump                `yaml:"dump"`
	Lock            Lock                `yaml:"lock"`
	Graph           Graph               `yaml:"graph"`

	// Path is the file the config was read from, "" when there was none.
	Path string `yaml:"-"`
	// Extensions are the x-* keys, with ${VAR} expanded.
	Extensions map[string]yaml.Node `yaml:"-"`
}

// Connection is the connection section.
type Connection struct {
	DSN           string            `yaml:"dsn"`
	Hosts         []string          `yaml:"hosts"`
	Database      string            `yaml:"database"`
	User          string            `yaml:"user"`
	Password      string            `yaml:"password"`
	Secure        bool              `yaml:"secure"`
	TLSSkipVerify bool              `yaml:"tls_skip_verify"`
	Settings      map[string]string `yaml:"settings"`
	DialTimeout   Duration          `yaml:"dial_timeout"`
	HTTPURL       string            `yaml:"http_url"` //nolint:tagliatelle // spec name
}

// Topology is the topology section.
type Topology struct {
	Mode         string            `yaml:"mode"` // single | cluster
	Cluster      string            `yaml:"cluster"`
	StateEngine  string            `yaml:"state_engine"`
	InsertQuorum *int              `yaml:"insert_quorum"` // nil: replicas of the versions table; 0: off
	Settings     map[string]string `yaml:"settings"`
	DDLQueuePath string            `yaml:"ddl_queue_path"`
}

// State names the state tables.
type State struct {
	VersionsTable   string `yaml:"versions_table"`
	RepeatableTable string `yaml:"repeatable_table"`
	LockTable       string `yaml:"lock_table"`
}

// Policy applies to the objects its match selects (added to the default policies).
type Policy struct {
	Match    Match    `yaml:"match"`
	Replicas string   `yaml:"replicas"`
	Exempt   []string `yaml:"exempt"`
	Tags     []string `yaml:"tags"`
}

// Match selects objects by kind and engine (path patterns).
type Match struct {
	Kind   []string `yaml:"kind"`
	Engine []string `yaml:"engine"`
}

// Group tags the objects of a folder of schema/.
type Group struct {
	Tags []string `yaml:"tags"`
}

// Rule turns a rule on or off; other keys are parameters of a custom rule (no built-in
// rule has any, CheckRules refuses them).
type Rule struct {
	Enabled *bool          `yaml:"enabled"`
	Params  map[string]any `yaml:",inline"`
}

// Adopt is the adopt section.
type Adopt struct {
	Auto             bool           `yaml:"auto"`
	ApplyRepeatables bool           `yaml:"apply_repeatables"`
	Preconditions    []Precondition `yaml:"preconditions"`
}

// Precondition is a query that must return true before adopt.
type Precondition struct {
	Name  string `yaml:"name"`
	Query string `yaml:"query"`
}

// Verify is the verify section (v0.2: refused when set).
type Verify struct {
	Ignore []string `yaml:"ignore"`
}

// Dump is the dump section.
type Dump struct {
	Replace        []Replace `yaml:"replace"`
	DatabaseVar    string    `yaml:"database_var"`
	ReplicatedArgs string    `yaml:"replicated_args"`
	// Vars is no longer supported; kept to explain the error.
	Vars []string `yaml:"vars"`
}

// Replace is a dump.replace rule.
type Replace struct {
	Pattern     string `yaml:"pattern"`
	Replacement string `yaml:"replacement"`
}

// Graph is the graph section.
type Graph struct {
	PassiveEngines   []string `yaml:"passive_engines"`
	StreamingEngines []string `yaml:"streaming_engines"`
	Opaque           []string `yaml:"opaque"`
}

// Lock is the lock section.
type Lock struct {
	Enabled          LockEnabled `yaml:"enabled"`
	TTL              Duration    `yaml:"ttl"`
	Timeout          Duration    `yaml:"timeout"`
	KeeperPathPrefix string      `yaml:"keeper_path_prefix"`
}

// LockEnabled is LockAuto (default), "true" or "false".
type LockEnabled string

// The values of topology.mode and lock.enabled.
const (
	ModeSingle  = "single"
	ModeCluster = "cluster"

	LockAuto  LockEnabled = "auto"
	LockTrue  LockEnabled = "true"
	LockFalse LockEnabled = "false"
)

// UnmarshalYAML accepts auto or a boolean.
func (l *LockEnabled) UnmarshalYAML(n *yaml.Node) error {
	if n.Value == string(LockAuto) {
		*l = LockAuto

		return nil
	}
	b, err := strconv.ParseBool(n.Value)
	if err != nil {
		return fmt.Errorf("%w: line %d: lock.enabled must be auto, true or false, got %q", ErrInvalid, n.Line, n.Value)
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
	return &Config{ModulesDir: "modules", Topology: Topology{Mode: ModeSingle}, Lock: Lock{Enabled: LockAuto}}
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
		return nil, err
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
	if err := expand(root, "", envsub.Lookup(lookup)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	c.Extensions = make(map[string]yaml.Node)
	var content []*yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		if k := root.Content[i].Value; strings.HasPrefix(k, "x-") {
			c.Extensions[k] = *root.Content[i+1]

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

// expand substitutes ${VAR} in every scalar value (not in keys) except
// dump.replace[].replacement, whose ${VAR} are SQL placeholders written by dump. A value
// that became a boolean or a number loses its string tag, so that "${ALLOW}" fills a
// bool field.
func expand(n *yaml.Node, path string, lookup envsub.Lookup) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if path == "dump.replace[].replacement" {
			return nil
		}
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
			errs = append(errs, expand(n.Content[i+1], strings.TrimPrefix(path+"."+n.Content[i].Value, "."), lookup))
		}

		return errors.Join(errs...)
	case yaml.SequenceNode, yaml.DocumentNode:
		var errs []error
		for _, c := range n.Content {
			errs = append(errs, expand(c, path+"[]", lookup))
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
	case ModeCluster:
		if c.Topology.Cluster == "" {
			errs = append(errs, fmt.Errorf("%w: topology.cluster is required in cluster mode", ErrInvalid))
		}
	default:
		errs = append(errs, fmt.Errorf("%w: topology.mode must be single or cluster, got %q", ErrInvalid,
			c.Topology.Mode))
	}
	if c.Connection.DSN != "" && len(c.Connection.Hosts) > 0 {
		errs = append(errs, fmt.Errorf("%w: connection: use either dsn or hosts", ErrInvalid))
	}
	errs = append(errs, c.checkPolicies()...)
	for _, k := range slices.Sorted(maps.Keys(c.Naming)) {
		if !slices.Contains(project.Kinds, k) {
			errs = append(errs, fmt.Errorf("%w: naming: unknown kind %q (known: %s)", ErrInvalid, k,
				strings.Join(project.Kinds, ", ")))
		}
		if _, err := path.Match(c.Naming[k], ""); err != nil {
			errs = append(errs, fmt.Errorf("%w: naming.%s: pattern %q: %w", ErrInvalid, k, c.Naming[k], err))
		}
	}
	for name := range c.Vars {
		if !envsub.ValidName(name) {
			errs = append(errs, fmt.Errorf("%w: vars: invalid variable name %q (want ^[A-Z][A-Z0-9_]*$)", ErrInvalid,
				name))
		}
	}
	if len(c.ModuleSets) > 0 {
		errs = append(errs, fmt.Errorf("%w: module_sets is not implemented yet (v0.2)", ErrInvalid))
	}
	if len(c.Verify.Ignore) > 0 {
		errs = append(errs, fmt.Errorf("%w: verify.ignore is not implemented yet (v0.2)", ErrInvalid))
	}
	if c.Dump.Vars != nil {
		errs = append(errs, fmt.Errorf("%w: dump.vars is removed: schema refresh keeps unchanged files verbatim "+
			"and takes changed objects from the statements that defined them (docs/guides/CONFIGURATION.md)",
			ErrInvalid))
	}
	for i, p := range c.Adopt.Preconditions {
		if p.Name == "" || p.Query == "" {
			errs = append(errs, fmt.Errorf("%w: adopt.preconditions[%d]: name and query are required", ErrInvalid, i))
		}
	}

	return errors.Join(errs...)
}

func (c *Config) checkPolicies() []error {
	var errs []error
	for i, p := range c.Policies {
		if r := project.Replicas(p.Replicas); r != "" && r != project.ReplicasAll && r != project.ReplicasOne {
			errs = append(errs, fmt.Errorf("%w: policies[%d]: replicas must be all or one, got %q", ErrInvalid, i,
				p.Replicas))
		}
		for _, k := range p.Match.Kind {
			if !slices.Contains(project.Kinds, k) {
				errs = append(errs, fmt.Errorf("%w: policies[%d]: unknown kind %q (known: %s)", ErrInvalid, i, k,
					strings.Join(project.Kinds, ", ")))
			}
		}
		for _, e := range p.Match.Engine {
			if _, err := path.Match(e, ""); err != nil {
				errs = append(errs, fmt.Errorf("%w: policies[%d]: engine pattern %q: %w", ErrInvalid, i, e, err))
			}
		}
	}

	return errs
}

// BuiltinRules are the names of the built-in rules: the static rules, the database-level
// layer_dependencies (run by `modhouse test`) and the rules of v0.2.
var BuiltinRules = builtinRules()

func builtinRules() []string {
	var out []string
	for _, r := range rules.Builtin() {
		out = append(out, r.Name())
	}

	return append(append(out, project.RuleLayerDependencies), PlannedRules...)
}

// PlannedRules are the built-in rules of v0.2: they may be turned off, but turning one
// on is an error until it is implemented.
var PlannedRules = []string{"no_foreign_writes", "module_visibility", "external_engines_tagged", "single_consumer"}

// CheckRules reports rules in the config that are neither built in nor in custom, keys
// other than enabled under a built-in rule (none has parameters: a typo such as
// `enable: false` would leave the rule on), and planned rules turned on.
func (c *Config) CheckRules(custom ...string) error {
	var unknown, params, planned []string
	for _, name := range slices.Sorted(maps.Keys(c.Rules)) {
		switch {
		case slices.Contains(custom, name):
		case !slices.Contains(BuiltinRules, name):
			unknown = append(unknown, name)
		case len(c.Rules[name].Params) > 0:
			for _, k := range slices.Sorted(maps.Keys(c.Rules[name].Params)) {
				params = append(params, name+"."+k)
			}
		case slices.Contains(PlannedRules, name) && c.Rules[name].Enabled != nil && *c.Rules[name].Enabled:
			planned = append(planned, name)
		}
	}
	var errs []error
	if len(unknown) > 0 {
		errs = append(errs, fmt.Errorf("%w: unknown rules: %s", ErrInvalid, strings.Join(unknown, ", ")))
	}
	if len(params) > 0 {
		errs = append(errs, fmt.Errorf("%w: unknown keys under built-in rules (only enabled): %s", ErrInvalid,
			strings.Join(params, ", ")))
	}
	if len(planned) > 0 {
		errs = append(errs, fmt.Errorf("%w: rules not implemented yet (v0.2): %s", ErrInvalid,
			strings.Join(planned, ", ")))
	}

	return errors.Join(errs...)
}

// ApplyEnv applies the MODHOUSE_* overrides (MODHOUSE_DSN, MODHOUSE_MODULES_DIR).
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
}

// SetDSN replaces the connection target by a DSN; other connection settings are kept.
func (c *Config) SetDSN(dsn string) {
	c.Connection.DSN, c.Connection.Hosts = dsn, nil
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

// Extension decodes the x-* key into v; it reports false when the key is absent.
func (c *Config) Extension(key string, v any) (bool, error) {
	n, ok := c.Extensions[key]
	if !ok {
		return false, nil
	}

	return true, n.Decode(v)
}
