// Package project is the domain model of a modhouse project: modules, schema files,
// migrations, schema.lock and what module.yaml says of its objects. Of the other modhouse packages it imports only
// the vocabulary of kinds (internal/kind); internal/loader fills it from an fs.FS.
package project

import (
	"fmt"
	"iter"
	"maps"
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

// StreamingEngines are the lazy streaming engines: they read only once an MV is attached
// (the default of graph.streaming_engines), and their tables get the built-in tag
// external, as they read a broker an environment may not have.
var StreamingEngines = []string{"Kafka", "RabbitMQ", "NATS", "FileLog", "S3Queue", "AzureQueue"}

// TagExternal is the built-in tag of the tables of StreamingEngines.
const TagExternal = "external"

// ObjectEntry is an entry of objects in module.yaml: what is special about the objects
// of the module whose names its key matches (a name or a path.Match pattern).
type ObjectEntry struct {
	Pattern string
	// Allow maps the rules not checked on the objects to the reason.
	Allow map[string]string
	// Replicas is where the objects exist in cluster topology; "" leaves the default.
	Replicas Replicas
	// Opaque objects have references schema refresh cannot see (a computed dictionary
	// name, a Merge regex, a remote table function): not refused, initiators.
	Opaque bool
	// InitialData: the rows of the table Pattern names exactly are a part of the module
	// (InitialDataDir), exported by schema dump and restored by schema install.
	InitialData bool
}

// Matches reports whether the entry applies to the object named name.
func (e ObjectEntry) Matches(name string) bool {
	ok, _ := path.Match(e.Pattern, name)

	return ok
}

// Effect is what modhouse knows of an object besides its DDL: the built-in defaults,
// the folders of its schema file and the entries of objects of its module.
type Effect struct {
	Replicas Replicas
	Allow    []string
	Tags     []string
}

// Allows reports whether the rule is not checked on the object.
func (e Effect) Allows(rule string) bool { return slices.Contains(e.Allow, rule) }

// EffectOf returns the effect on the object named name, of the kind and engine, in the
// schema file at rel (relative to schema/; "" for an object without one) of module m
// (nil: the built-in defaults only). Built in: a refreshable view is on one replica and
// created without ON CLUSTER, the tables of StreamingEngines are tagged external. In
// a Replicated database (replicated) every object is on every replica and no placement
// applies. Every folder of rel is a tag; the entries matching the name add their
// allowed rules and placement.
func EffectOf(m *Module, name, k, engine, rel string, replicated bool) Effect {
	e := Effect{Replicas: ReplicasAll}
	if k == kind.RMV && !replicated {
		e.Replicas, e.Allow = ReplicasOne, []string{RuleOnCluster}
	}
	if slices.Contains(StreamingEngines, engine) {
		e.Tags = append(e.Tags, TagExternal)
	}
	if dir := path.Dir(rel); rel != "" && dir != "." {
		e.Tags = append(e.Tags, strings.Split(dir, "/")...)
	}
	if m == nil {
		return e
	}
	for _, o := range m.Objects {
		if !o.Matches(name) {
			continue
		}
		e.Allow = append(e.Allow, slices.Sorted(maps.Keys(o.Allow))...)
		if o.Replicas != "" && !replicated {
			e.Replicas = o.Replicas
		}
	}

	return e
}

// OpaqueOf returns the objects of names an opaque entry of objects declares, of any
// module: rule module_visibility refuses one matching an object of another module.
func (p *Project) OpaqueOf(names iter.Seq[string]) map[string]bool {
	out := make(map[string]bool)
	for name := range names {
		for _, m := range p.Modules {
			if slices.ContainsFunc(m.Objects, func(o ObjectEntry) bool { return o.Opaque && o.Matches(name) }) {
				out[name] = true
			}
		}
	}

	return out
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
	// Objects are the entries of objects in module.yaml, by key.
	Objects []ObjectEntry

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
	// Consumers are the folders of tests/contracts/, one per consumer, by name
	// (docs/spec/TESTS_FORMAT.md, "Contracts of consumers").
	Consumers []Consumer
	// Data are the files of InitialDataDir by the object they hold the rows of, read only
	// for a module with initial data. One over MaxDataBytes has no Content.
	Data    map[string]*DataFile
	HasLock bool  // schema.lock exists
	Lock    *Lock // parsed schema.lock, nil when absent or unreadable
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

// InitialData returns the tables of the module whose rows are a part of it, sorted.
func (m *Module) InitialData() []string {
	var out []string
	for _, o := range m.Objects {
		if o.InitialData {
			out = append(out, o.Pattern)
		}
	}

	return out
}

// HasInitialData reports whether rows are a part of the module: module.yaml declares
// them, or schema.lock has some.
func (m *Module) HasInitialData() bool {
	return len(m.InitialData()) > 0 || m.Lock != nil && m.Lock.HasData()
}

// DataFile holds the rows of a table: one JSON object per line (JSONEachRow), sorted.
type DataFile struct {
	File

	Size int64
}

// DataPath is the path of the file with the rows of an object, relative to its module.
func DataPath(object string) string { return path.Join(InitialDataDir, object+DataExt) }

// Limits of the initial data of one table: those of a journal of migrations, not of a
// data set. schema dump and schema install refuse more and truncate nothing.
const (
	MaxDataRows  = 10_000
	MaxDataBytes = 4 << 20
)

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
	// InitialDataDir holds the rows of the tables with initial_data, <object>DataExt each.
	InitialDataDir = "data"
	DataExt        = ".jsonl"
	LockFile       = "schema.lock"
	TestsDir       = "tests"
	// ContractsDir and ScenariosDir are the folders of tests/ (docs/spec/TESTS_FORMAT.md).
	ContractsDir = "contracts"
	ScenariosDir = "scenarios"
)

// DumpDir is where a dump prepares the files of a module, next to schema/, and DumpOld
// where it keeps the previous ones until the new are in place. Left behind, DumpOld
// holds the only copy of them (a dump killed between its renames).
const (
	DumpDir = ".modhouse-dump"
	DumpOld = DumpDir + "/old"
)

// Consumer is the folder of a consumer in tests/contracts/: the queries an application
// runs, as files (docs/spec/TESTS_FORMAT.md, "Contracts of consumers").
type Consumer struct {
	// Name is the name of the folder.
	Name string
	// Dir is its path in the fs.FS (through the symlink when it is one).
	Dir string
	// Problem is why it cannot be read: a symlink to nothing or out of the project; ""
	// when it can.
	Problem string
}
