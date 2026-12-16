package engine

import (
	"cmp"
	"context"
	"database/sql"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/state"
)

// VarSource provides values for ${NAME} placeholders in SQL files.
type VarSource interface {
	// LookupVar returns the value and whether the variable is defined. An empty value
	// is a defined value.
	LookupVar(name string) (string, bool)
}

// Vars is a VarSource backed by a map.
type Vars map[string]string

// LookupVar implements VarSource.
func (v Vars) LookupVar(name string) (string, bool) {
	s, ok := v[name]

	return s, ok
}

// Option configures an Engine.
type Option func(*options)

type options struct {
	topology      Topology
	naming        project.Naming
	layers        project.Layers
	levels        map[string]RuleLevel      // levels set by the project, by rule
	skip          map[string]bool           // project errors not run (tests only, export_test.go)
	ruleParams    map[string]map[string]any // parameters of rules, by rule
	vars          VarSource
	logger        *slog.Logger
	rootName      string
	lock          LockConfig
	adopt         AdoptConfig
	allowRollback bool
	appliedBy     string
	runID         string
	steps         func(RunStep)
	dump          DumpConfig
	classes       ddl.ClassConfig     // of graph, set by New
	ddlSettings   clickhouse.Settings // state.DDLSettings of the topology, set by New; clone to change
	graph         GraphConfig
	scratch       NewDatabase
	parallel      int
}

func defaultOptions() options {
	host, _ := os.Hostname()

	return options{
		levels:    make(map[string]RuleLevel),
		skip:      make(map[string]bool),
		logger:    slog.New(slog.DiscardHandler),
		lock:      DefaultLockConfig(),
		appliedBy: host,
		runID:     NewRunID(),
		parallel:  DefaultParallel,
	}
}

// StateTables are the names of the state tables (docs/spec/STATE_TABLES.md).
type StateTables = state.Tables

// DefaultStateTables returns modhouse_versions, modhouse_lock.
func DefaultStateTables() StateTables { return state.DefaultTables() }

// LockConfig configures the lock of the database (docs/spec/STATE_TABLES.md,
// "modhouse_lock"): a KeeperMap row in cluster topology, generations of a table on a
// single server.
type LockConfig struct {
	// Off turns the lock off (lock.enabled: false); it is on by default.
	Off bool
	// TTL after which a lock without heartbeat may be taken over; default 2m. Below
	// Timeout, so that a run waiting for the lock of a run that died takes it over.
	TTL time.Duration
	// Timeout is how long to wait for a held lock (and for unfinished distributed DDL);
	// default 5m.
	Timeout time.Duration
	// KeeperPathPrefix is the KeeperMap root of a cluster; default "/modhouse".
	KeeperPathPrefix string
}

// DefaultLockConfig returns the default lock configuration.
func DefaultLockConfig() LockConfig {
	return LockConfig{TTL: 2 * time.Minute, Timeout: 5 * time.Minute, KeeperPathPrefix: "/modhouse"}
}

// Precondition is an SQL query that must return true (or 1) before adopt.
type Precondition struct {
	Name  string
	Query string
}

// AdoptConfig configures adopt.
type AdoptConfig struct {
	Preconditions []Precondition
}

// DumpConfig configures Dump and the schema.lock hashes (dump in modhouse.yaml).
type DumpConfig struct {
	// ReplicatedArgs replaces the path and replica arguments of replicated engines,
	// e.g. "'/clickhouse/{cluster}/{shard}/{database}/{table}-{uuid}', '{replica}'".
	// Empty omits server defaults in replicated topology; otherwise keeps them as
	// ClickHouse reports them, with the database name in the path replaced by {database}.
	ReplicatedArgs string
	// DatabaseVar is the variable that replaces the database name inside string
	// literals: dictionary DB '...' and qualified names in dictionary queries, e.g.
	// CLICKHOUSE_DB. Empty keeps the name (prefixes outside literals are always
	// stripped).
	DatabaseVar string
	// Exclude are path.Match patterns of objects of another tool (the journal of an
	// external migrator): a dump does not write them, diff and schema install do not
	// compare or count them.
	Exclude []string
	// InitialData are exact names of small independent tables whose rows are captured.
	InitialData []string
}

// WithTopology sets the topology; default a single server (Topology{}).
func WithTopology(t Topology) Option { return func(o *options) { o.topology = t } }

// WithNaming sets the name patterns of rule naming (path.Match, checked against the
// name after the module prefix) by kind, role and engine; an object without one is free.
func WithNaming(n Naming) Option {
	return func(o *options) {
		o.naming = Naming{Kinds: maps.Clone(n.Kinds), Roles: maps.Clone(n.Roles), Engines: maps.Clone(n.Engines)}
	}
}

// WithLayers sets the layers of rule layer_order and of the model checks; without them
// those check nothing that needs a layer.
func WithLayers(l Layers) Option { return func(o *options) { o.layers = l } }

// WithRuleLevel sets the level of a rule (modhouse.yaml rules.<name>); the rules a
// project does not set have their default level (rules.DefaultLevel).
func WithRuleLevel(rule string, level RuleLevel) Option {
	return func(o *options) { o.levels[rule] = level }
}

// WithRuleParams sets the parameters of a rule (modhouse.yaml rules.<name>).
func WithRuleParams(rule string, params map[string]any) Option {
	return func(o *options) {
		if o.ruleParams == nil {
			o.ruleParams = make(map[string]map[string]any)
		}
		o.ruleParams[rule] = maps.Clone(params)
	}
}

// WithVars sets the source of values for ${NAME} placeholders. Without it no variable
// is defined.
func WithVars(src VarSource) Option { return func(o *options) { o.vars = src } }

// WithLogger sets the logger; default discards all records.
func WithLogger(l *slog.Logger) Option { return func(o *options) { o.logger = l } }

// WithRootModuleName names the module of a single-module project whose module.yaml
// has no name (an fs.FS root has no directory name). Default "main".
func WithRootModuleName(name string) Option { return func(o *options) { o.rootName = name } }

// WithLock configures the lock; zero durations and an empty prefix keep the
// defaults.
func WithLock(c LockConfig) Option {
	return func(o *options) {
		d := DefaultLockConfig()
		o.lock = LockConfig{
			Off:              c.Off,
			TTL:              cmp.Or(c.TTL, d.TTL),
			Timeout:          cmp.Or(c.Timeout, d.Timeout),
			KeeperPathPrefix: cmp.Or(c.KeeperPathPrefix, d.KeeperPathPrefix),
		}
	}
}

// WithAdopt configures adopt.
func WithAdopt(c AdoptConfig) Option { return func(o *options) { o.adopt = c } }

// DefaultParallel is the number of schema objects a fresh install creates at a time.
const DefaultParallel = 4

// WithParallel sets how many schema objects of one level of the dependency graph a
// fresh install creates at a time, each on its own connection (install.parallel;
// docs/DESIGN.md, "Order"); 1 creates them one by one, below 1 keeps the default.
func WithParallel(n int) Option {
	return func(o *options) {
		if n >= 1 {
			o.parallel = n
		}
	}
}

// WithAllowRollback enables Rollback and Reapply (allow_rollback); default false.
func WithAllowRollback(allow bool) Option { return func(o *options) { o.allowRollback = allow } }

// WithRunID sets the identifier of the run, the last part of the owner of the lock
// (host:pid:run_id); default NewRunID per Engine.
func WithRunID(id string) Option { return func(o *options) { o.runID = id } }

// WithSteps calls fn with every journal event the Engine records, also one whose write
// fails: the steps of the run (docs/spec/OUTPUT.md, "Output"). Not for scratch databases.
func WithSteps(fn func(RunStep)) Option { return func(o *options) { o.steps = fn } }

// recorded is the state.Config.Recorded of the steps, nil without WithSteps.
func (o *options) recorded() func(state.Event) {
	if o.steps == nil {
		return nil
	}

	return func(e state.Event) {
		outcome := "applied"
		if e.Action == state.Failed || e.Action == state.Unknown {
			outcome = string(e.Action)
		}
		o.steps(RunStep{
			Module: e.Module, Version: e.Version, File: e.File, Action: string(e.Action), Outcome: outcome,
			Error: e.Error, DurationMS: e.Duration.Milliseconds(),
		})
	}
}

// WithDump configures Dump and schema.lock.
func WithDump(c DumpConfig) Option { return func(o *options) { o.dump = c } }

// NewDatabase creates an empty scratch database and returns a connection to it and a
// function that drops it.
type NewDatabase func(ctx context.Context) (*sql.DB, func() error, error)

// WithScratch gives schema refresh a second scratch database when objects changed: the
// written schema/ is installed there and compared with the first one, the proof of the
// written files (docs/DESIGN.md, "Schema refresh").
func WithScratch(newDB NewDatabase) Option { return func(o *options) { o.scratch = newDB } }

// GraphConfig configures the object graph (graph in modhouse.yaml; docs/DESIGN.md,
// "Order"). Engine names are path.Match patterns.
type GraphConfig struct {
	// PassiveEngines are added to DefaultPassiveEngines: table engines that receive data
	// only through INSERT. An object with any other engine is an initiator.
	PassiveEngines []string
	// StreamingEngines are added to DefaultStreamingEngines: lazy streaming engines,
	// passive until an MV is attached to them; the MV is an initiator.
	StreamingEngines []string
}

// DefaultPassiveEngines are the table engines known to receive data only through
// INSERT (docs/DESIGN.md, "Order"), streaming engines included.
func DefaultPassiveEngines() []string {
	return append([]string{
		"*MergeTree", "Log", "TinyLog", "StripeLog", "Memory", "Null", "Set", "Join", "Buffer", "Distributed",
		"KeeperMap", "EmbeddedRocksDB", "Merge", "Dictionary", "GenerateRandom",
		"URL", "S3", "File", "MySQL", "PostgreSQL", "MongoDB", "Redis", "SQLite", "AzureBlobStorage", "HDFS",
		"JDBC", "ODBC", "Hive", "Iceberg*", "DeltaLake*", "Hudi",
	}, DefaultStreamingEngines()...)
}

// DefaultStreamingEngines are the lazy streaming engines: they read only once an MV is
// attached (verified for Kafka and S3Queue, docs/research/SERVER_FACTS.md).
func DefaultStreamingEngines() []string { return slices.Clone(project.StreamingEngines) }

// WithGraph sets the configuration of the object graph.
func WithGraph(c GraphConfig) Option { return func(o *options) { o.graph = c } }

// classesWith is the class configuration of the engine with the objects of g that
// objects of a module.yaml of p declares opaque.
func (e *Engine) classesWith(p *Project, g *ddl.Graph) ddl.ClassConfig {
	cc := e.opts.classes
	cc.Opaque = p.OpaqueOf(maps.Keys(g.Objects))

	return cc
}

// classConfig is the ClassConfig of the engine's GraphConfig, without opaque objects
// (classesWith adds those of a project).
func (o *options) classConfig() ddl.ClassConfig {
	return ddl.ClassConfig{
		Passive:   matchEngine(append(DefaultPassiveEngines(), o.graph.PassiveEngines...)),
		Streaming: matchEngine(append(DefaultStreamingEngines(), o.graph.StreamingEngines...)),
	}
}

func matchEngine(patterns []string) func(string) bool {
	return func(engine string) bool {
		for _, p := range patterns {
			if ok, _ := path.Match(p, engine); ok {
				return true
			}
		}

		return false
	}
}

// RunOption configures one operation.
type RunOption func(*runOptions)

type runOptions struct {
	modules         []string
	base            fs.FS
	afterBase       func(context.Context) error
	aroundMigration AroundMigrationFunc
	skipTags        []string
	dryRun          bool
	allowOutOfOrder bool
	to              int64
	noLock          bool
	noVerify        bool
	objects         []string
	previous        *previousFiles
	owners          map[string]string
	explain         bool
	sourceOrder     bool
	oneByOne        bool
	checkSource     bool
}

// Explain makes Plan / Install explain the objects of the modules they bootstrap: the
// order class of every object and why, and what it references (from schema.lock).
func Explain() RunOption { return func(o *runOptions) { o.explain = true } }

// Modules selects modules; empty names are ignored, so a list may be built from env.
// Dependencies are always included. Without it all modules are selected.
func Modules(names ...string) RunOption {
	return func(o *runOptions) {
		for _, n := range names {
			if n != "" {
				o.modules = append(o.modules, n)
			}
		}
	}
}

// BaseFS is the modules fs.FS at the base revision: Validate then also runs the rules
// that compare with it (migration_order, rename_of_view_source, …); InstallScratch and
// RefreshSchemas install it before the modules of the Engine. nil is no base.
func BaseFS(fsys fs.FS) RunOption { return func(o *runOptions) { o.base = fsys } }

// AfterBase runs f when InstallScratch has installed the base (BaseFS), before the head:
// the database then holds the schema of the base revision (rule public_contract reads
// its columns).
func AfterBase(f func(context.Context) error) RunOption {
	return func(o *runOptions) { o.afterBase = f }
}

// AroundMigrationFunc runs apply, the execution of the migration version of module, with
// what must happen before and after it.
type AroundMigrationFunc func(ctx context.Context, module string, version int64,
	apply func(context.Context) error) error

// AroundMigration runs every migration an install executes through f: the tests of a
// migration load their data before it and check after (check consistency, on its upgrade
// path; InstallScratch passes it to the head only). nil runs the migrations directly.
func AroundMigration(f AroundMigrationFunc) RunOption {
	return func(o *runOptions) { o.aroundMigration = f }
}

// SkipTags skips the schema objects with any of the tags (the built-in external, the
// folders of their files) and
// every object that references a skipped one (bootstrap, verify, adopt checks).
// Migrations always run.
func SkipTags(tags ...string) RunOption {
	return func(o *runOptions) { o.skipTags = append(o.skipTags, tags...) }
}

// DryRun plans without executing or recording anything; the returned plan carries the
// SQL that would run.
func DryRun() RunOption { return func(o *runOptions) { o.dryRun = true } }

// AllowOutOfOrder lets Install execute a pending migration older than the latest
// applied one of its module (development databases).
func AllowOutOfOrder() RunOption { return func(o *runOptions) { o.allowOutOfOrder = true } }

// To makes Plan / Install stop at a migration version of the selected modules: their
// pending migrations up to and including it run, the later ones stay pending
// (docs/spec/CLI.md, "install"). The database must be managed and every selected module
// installed: a bootstrap installs the last version of a module, not an earlier one.
func To(version int64) RunOption { return func(o *runOptions) { o.to = version } }

// NoLock skips the lock for this run.
func NoLock() RunOption { return func(o *runOptions) { o.noLock = true } }

// NoVerify skips the verification after Install and Adopt.
func NoVerify() RunOption { return func(o *runOptions) { o.noVerify = true } }

// Owners maps object names to modules. Install (and InstallScratch) records in it every
// object that appeared during the part of a module (its schema and migrations), unless
// the object is already in the map; Dump leaves out an object the map gives to another
// module, unless the dumped module declares it. So objects created
// by migrations but not yet in schema/ are attributed to the module that created them
// when several modules share a scratch database (schema refresh, check consistency).
func Owners(m map[string]string) RunOption { return func(o *runOptions) { o.owners = m } }

// Objects limits Dump to objects whose names match any of the glob patterns
// (path.Match syntax).
// previousFiles are the files of an earlier dump elsewhere (OutputFiles).
type previousFiles struct {
	schema []*project.File
	lock   *project.Lock
}

// OutputFiles makes Dump take the previous files of the module from where it writes
// (schema dump --out) rather than from the module: the schema files, paths relative to
// the schema directory, and the schema.lock next to them (nil without one).
func OutputFiles(schema []*project.File, lock *project.Lock) RunOption {
	return func(o *runOptions) { o.previous = &previousFiles{schema, lock} }
}

func Objects(patterns ...string) RunOption {
	return func(o *runOptions) { o.objects = append(o.objects, patterns...) }
}

// sourceOrder orders a scratch install by the references in the schema files instead of
// schema.lock (InstallScratch: schema refresh writes the lock, check consistency installs
// revisions whose lock may be stale); the server proves the graph afterwards.
func sourceOrder() RunOption { return func(o *runOptions) { o.sourceOrder = true } }

// oneByOne creates the schema objects one by one whatever install.parallel says: the
// scratch installs of schema refresh, whose references are those refresh is about to
// check against the server.
func oneByOne() RunOption { return func(o *runOptions) { o.oneByOne = true } }

// checkSource checks that expansion does not change the shape of the source
// statements used by schema refresh.
func checkSource() RunOption { return func(o *runOptions) { o.checkSource = true } }

func newRunOptions(opts []RunOption) runOptions {
	var o runOptions
	for _, opt := range opts {
		opt(&o)
	}

	return o
}
