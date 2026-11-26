// Package project is the domain model of a modhouse project: modules, schema files,
// migrations, schema.lock and policies. Of the other modhouse packages it imports only
// the vocabulary of kinds (internal/kind); internal/loader fills it from an fs.FS.
package project

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
)

// Replicas tells where an object exists in cluster topology.
type Replicas string

const (
	ReplicasAll Replicas = "all"
	// ReplicasOne is one copy in the cluster, as an object without ON CLUSTER is created
	// on the connected server (the default of an RMV).
	ReplicasOne Replicas = "one"
	// ReplicasOnePerShard is one copy on every shard, for an RMV that reads local tables;
	// its DDL places it so (e.g. ON CLUSTER of a cluster of one replica per shard).
	ReplicasOnePerShard Replicas = "one_per_shard"
)

// Kinds are the kinds a policy or a naming pattern may name; function is a kind of
// v0.2 (docs/DESIGN.md, "v0.2"), which no object has yet.
var Kinds = []string{kind.Table, kind.View, kind.MV, kind.RMV, kind.Dict, "function", kind.Other}

// Roles of tables a naming pattern may name besides the kinds (rule naming): a stream
// is a table of a streaming engine (Kafka, RabbitMQ, NATS, FileLog, S3Queue, … and
// graph.streaming_engines), a raw table is the target of a materialized view that
// fires on a stream.
const (
	RoleStream = "stream"
	RoleRaw    = "raw"
)

// Roles are the roles a naming pattern may name.
var Roles = []string{RoleStream, RoleRaw}

// Naming are the name patterns of rule naming (path.Match, checked against the name
// after the module prefix). The most specific one that applies to an object is its
// pattern: of its engine, else of its role, else of its kind; an object without one is
// free. A name that matches the pattern of an engine, role or kind the object does not
// have is refused too (a table named v_x). The pattern of role stream may hold
// EngineVar, the engine of the table in lower case: "{engine}_*" is kafka_* for Kafka,
// nats_* for NATS.
type Naming struct {
	Kinds map[string]string
	Roles map[string]string
	// Engines are keyed by an engine name pattern (path.Match), e.g. Kafka, Distributed;
	// of several matching an engine the longest applies.
	Engines map[string]string
}

// Empty reports whether no pattern is set.
func (n Naming) Empty() bool { return len(n.Kinds)+len(n.Roles)+len(n.Engines) == 0 }

// EngineVar is the engine of a stream in its pattern (Naming).
const EngineVar = "{engine}"

// NamingStandards are the built-in sets of patterns (naming.standard in modhouse.yaml):
// recommended is the convention of docs/guides/POLICY.md.
var NamingStandards = map[string]Naming{
	"recommended": recommendedNaming(),
}

func recommendedNaming() Naming {
	return Naming{
		Kinds: map[string]string{kind.View: "v_*", kind.MV: "mv_*", kind.RMV: "rmv_*", kind.Dict: "dict_*"},
		Roles: map[string]string{RoleStream: EngineVar + "_*", RoleRaw: "raw_*"},
	}
}

// Selector matches objects by kind, engine and the folder of their schema file; an empty
// list matches everything. Engines are path.Match patterns; a folder is relative to
// schema/, its subfolders included.
type Selector struct {
	Kind   []string
	Engine []string
	Folder []string
}

// Matches reports whether an object of the kind and engine, in the schema file at rel
// (relative to schema/; "" for an object without one), is selected.
func (s Selector) Matches(kind, engine, rel string) bool {
	if len(s.Kind) > 0 && !slices.Contains(s.Kind, kind) {
		return false
	}
	if len(s.Folder) > 0 && !slices.ContainsFunc(s.Folder, func(f string) bool { return inFolder(f, rel) }) {
		return false
	}
	if len(s.Engine) == 0 {
		return true
	}
	for _, p := range s.Engine {
		if ok, _ := path.Match(p, engine); ok && engine != "" {
			return true
		}
	}

	return false
}

// Policy applies to the objects its selector matches: replica placement, rules not
// applied to their files, tags. Policies never define order.
type Policy struct {
	Match    Selector
	Replicas Replicas // "" leaves the placement as it is
	Allow    []string
	Tags     []string
}

// DefaultPolicies are the policies every project has (docs/DESIGN.md, "Kinds and
// policies"); the configured ones are added after them.
func DefaultPolicies() []Policy {
	return []Policy{
		{Match: Selector{Kind: []string{kind.RMV}}, Replicas: ReplicasOne, Allow: []string{RuleOnCluster}},
		{
			Match: Selector{Engine: []string{"Kafka", "RabbitMQ", "NATS", "FileLog", "S3Queue", "AzureQueue"}},
			Tags:  []string{"external"},
		},
	}
}

// ReplicatedPolicies returns the policies for a database with engine Replicated, where
// every object is on every replica: no placement applies, and a policy that placed its
// objects on one replica no longer allows on_cluster for them (the rule refuses ON
// CLUSTER there).
func ReplicatedPolicies(policies []Policy) []Policy {
	out := slices.Clone(policies)
	for i, p := range out {
		if p.Replicas == ReplicasOne || p.Replicas == ReplicasOnePerShard {
			out[i].Allow = slices.DeleteFunc(slices.Clone(p.Allow), func(r string) bool { return r == RuleOnCluster })
		}
		out[i].Replicas = ""
	}

	return out
}

// Effect is what the policies say about one object.
type Effect struct {
	Replicas Replicas
	Allow    []string
	Tags     []string
}

// Allows reports whether the rule is not applied to the object's file (allow of a policy).
func (e Effect) Allows(rule string) bool { return slices.Contains(e.Allow, rule) }

// Apply returns the effect of the policies on an object of the kind and engine in the
// schema file at rel (Selector.Matches): the union of the tags and allowed rules of every
// matching policy, the placement of the last one that sets it.
func Apply(policies []Policy, kind, engine, rel string) Effect {
	e := Effect{Replicas: ReplicasAll}
	for _, p := range policies {
		if !p.Match.Matches(kind, engine, rel) {
			continue
		}
		if p.Replicas != "" {
			e.Replicas = p.Replicas
		}
		e.Allow = append(e.Allow, p.Allow...)
		e.Tags = append(e.Tags, p.Tags...)
	}

	return e
}

// inFolder reports whether the schema file at rel (relative to schema/) is in folder dir
// or below it; "" and "." are every file.
func inFolder(dir, rel string) bool {
	dir = strings.Trim(dir, "/")

	return dir == "" || dir == "." || rel != "" && strings.HasPrefix(rel, dir+"/")
}

// Layout is the project layout.
type Layout string

const (
	SingleModule Layout = "single"
	MultiModule  Layout = "multi"
)

// Project is a loaded project.
type Project struct {
	Layout  Layout
	Modules []*Module // in directory order
}

// Module returns the first module with the name, or nil.
func (p *Project) Module(name string) *Module {
	for _, m := range p.Modules {
		if m.Name == name {
			return m
		}
	}

	return nil
}

// Module is one module of the project.
type Module struct {
	Name      string
	Dir       string // path in the fs.FS; "." for a single-module project at the root
	Manifest  string // path of module.yaml, "" when absent
	DependsOn []string
	Prefix    string
	// Exposes are the objects other modules may depend on (module.yaml exposes), when
	// HasExposes; without the key every object is exposed. `exposes: []` closes the module.
	Exposes    []string
	HasExposes bool
	// Layer is the layer of the module's objects whose names have no layer prefix
	// (modhouse.yaml layers); "" none.
	Layer string

	HasSchema bool // schema/ exists
	// Schema are the .sql files of schema/ and its subfolders, by path; folders never
	// define order.
	Schema     []*File
	Migrations []*Migration
	// Tests are the paths in the fs.FS of the files under tests/ (hidden ones skipped),
	// sorted; rule test_layout checks them (docs/spec/TESTS_FORMAT.md).
	Tests []string
	// Contracts are the objects of the contracts of the module: the names of
	// tests/contracts/*.csv.
	Contracts []string
	HasLock   bool  // schema.lock exists
	Lock      *Lock // parsed schema.lock, nil when absent or unreadable
	// LockErr is why schema.lock cannot be read (e.g. an older format); reported where
	// the lock is compared, so that schema refresh can still regenerate it.
	LockErr error
}

// SchemaFiles returns the schema files by path.
func (m *Module) SchemaFiles() []*File { return slices.Clone(m.Schema) }

// LastMigration returns the version of the newest migration of the module with a valid
// name; 0 when it has none.
func (m *Module) LastMigration() int64 {
	var out int64
	for _, mig := range m.Migrations {
		if mig.Valid {
			out = max(out, mig.Version)
		}
	}

	return out
}

// SchemaPath returns the path of a schema file relative to schema/.
func (m *Module) SchemaPath(f *File) string {
	return strings.TrimPrefix(f.Path, path.Join(m.Dir, SchemaDir)+"/")
}

// SQLFiles returns all SQL files of the module: schema and migrations.
func (m *Module) SQLFiles() []*File {
	out := m.SchemaFiles()
	for _, mig := range m.Migrations {
		out = append(out, &mig.File)
	}

	return out
}

// File is an SQL file.
type File struct {
	Path    string // path in the fs.FS
	Content []byte
}

// Name returns the base name of the file.
func (f *File) Name() string { return path.Base(f.Path) }

// Stem returns the base name without the .sql extension.
func (f *File) Stem() string { return strings.TrimSuffix(f.Name(), ".sql") }

// Migration is a file directly in migrations/.
type Migration struct {
	File
	// Version is the number the name starts with: a UTC timestamp YYYYMMDDHHMMSS for
	// the migrations modhouse creates, any number of up to 14 digits for ported ones.
	Version     int64
	Description string
	Valid       bool // name matches <version>_<description>.sql
	// Aliases are the names of the migration in a migrator used before modhouse
	// (-- +modhouse alias <name>): one, or several for a migration that squashes
	// several of the previous migrator.
	Aliases []string
}

// NotFileName says why an object name cannot be the stem of its schema file on every
// file system ("" when it can): a path separator, a character Windows refuses, a
// control character, a space, a leading dot, or a file name longer than 255 bytes
// (docs/DESIGN.md, "Naming and files").
func NotFileName(name string) string {
	switch {
	case name == "":
		return "empty"
	case strings.HasPrefix(name, "."):
		return "it starts with a dot"
	case len(name)+len(".sql") > maxFileName:
		return fmt.Sprintf("%s.sql is longer than %d bytes", name[:16]+"…", maxFileName)
	}
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			return "it contains a control character"
		case r == ' ':
			return "it contains a space"
		case strings.ContainsRune(`/\:*?"<>|`, r):
			return fmt.Sprintf("it contains %q", r)
		}
	}

	return ""
}

const maxFileName = 255

// Names of the rules that code outside the rules refers to.
const (
	RuleOnCluster          = "on_cluster"
	RuleSchemaLock         = "schema_lock"
	RuleModuleDependencies = "module_dependencies" // a check of modhouse test, not a static rule
)

// The layout of a module (docs/spec/MODULE_FORMAT.md).
const (
	ManifestFile  = "module.yaml"
	SchemaDir     = "schema"
	MigrationsDir = "migrations"
	LockFile      = "schema.lock"
	TestsDir      = "tests"
	// ContractsDir and ScenariosDir are the folders of tests/ (docs/spec/TESTS_FORMAT.md).
	ContractsDir = "contracts"
	ScenariosDir = "scenarios"
)
