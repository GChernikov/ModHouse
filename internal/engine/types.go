package engine

import (
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
	"github.com/gchernikov/modhouse/internal/state"
)

// Project model, read from the modules fs.FS (docs/spec/MODULE_FORMAT.md).
type (
	Project   = project.Project
	Module    = project.Module
	File      = project.File
	Migration = project.Migration
	Layout    = project.Layout
)

// Replicas tells where an object exists in cluster topology.
type Replicas = project.Replicas

const (
	ReplicasAll = project.ReplicasAll
	ReplicasOne = project.ReplicasOne
	// ReplicasOnePerShard is one copy on every shard.
	ReplicasOnePerShard = project.ReplicasOnePerShard
)

// Policies and groups (docs/DESIGN.md, "Kinds and policies"): a Policy applies to the
// objects its Selector matches by kind and engine; a Group tags the objects of a folder
// of schema/.
type (
	Policy   = project.Policy
	Selector = project.Selector
	Group    = project.Group
)

// Naming are the name patterns of rule naming by kind, role and engine (WithNaming).
type Naming = project.Naming

// Layers are the layers of a DWH (project.Layers).
type Layers = project.Layers

// DefaultPolicies are the policies of every project; WithPolicies adds to them.
func DefaultPolicies() []Policy { return project.DefaultPolicies() }

// Violation is a finding of a validation rule.
type Violation = rules.Violation

// Destruction is a statement of a migration that destroys data (rules.Destruction).
type Destruction = rules.Destruction

// RuleLevel is what a violation of a rule does (rules.Level).
type RuleLevel = rules.Level

// The levels of a rule.
const (
	LevelError    = rules.LevelError
	LevelWarning  = rules.LevelWarning
	LevelDisabled = rules.LevelDisabled
)

// ValidationReport is the result of Validate.
type ValidationReport struct {
	// Modules are the checked modules in install order.
	Modules    []string    `json:"modules"`
	Violations []Violation `json:"violations"`
	// Notes are what the rules could not check and why (e.g. references the server did
	// not confirm); not violations.
	Notes []string `json:"notes,omitempty"`
}

// OK reports whether no violation is an error (warnings do not fail).
func (r *ValidationReport) OK() bool { return r.Errors() == 0 }

// Errors returns the number of violations that are errors.
func (r *ValidationReport) Errors() int {
	n := 0
	for _, v := range r.Violations {
		if v.Level != LevelWarning {
			n++
		}
	}

	return n
}

// Mode is the state of the database found by Plan / Install.
type Mode string

const (
	// ModeFresh: no state tables.
	ModeFresh Mode = "fresh"
	// ModeManaged: state tables exist.
	ModeManaged Mode = "managed"
)

// ModuleAction is what Install does with a module.
type ModuleAction string

const (
	// ActionBootstrap installs a module that is not installed: its schema objects in the
	// order of schema.lock (the initiators in the tail of the plan), then the migrations
	// are recorded (or, for a module without schema/, executed).
	ActionBootstrap ModuleAction = "bootstrap"
	// ActionMigrate executes the pending migrations of an installed module.
	ActionMigrate ModuleAction = "migrate"
	// ActionAdopt records an existing schema without touching it.
	ActionAdopt ModuleAction = "adopt"
)

// Step tells whether a migration is executed or only recorded.
type Step string

const (
	StepExecute Step = "execute"
	StepRecord  Step = "record"
)

// Plan is what Install or Adopt does (or did).
type Plan struct {
	Mode Mode `json:"mode"`
	// Adopt is true when the plan adopts the database (Adopt or auto-adopt).
	Adopt   bool          `json:"adopt,omitempty"`
	Modules []*ModulePlan `json:"modules"`
	// Tail runs after every module (docs/DESIGN.md, "Order"): the initiators of the
	// bootstrapped modules and what references them. A bootstrapped module is recorded
	// installed once the tail is done.
	Tail *TailPlan `json:"tail,omitempty"`
	// To is the target version of the run (To): later migrations stay pending.
	To int64 `json:"to,omitempty"`
	// PartlyVerified: migrations after To stay pending, so the verification after applying
	// checked where the present objects are, not that every object exists (those
	// migrations may create the missing ones).
	PartlyVerified bool `json:"partly_verified,omitempty"`
}

// AfterTarget is the number of pending migrations later than To, left pending.
func (p *Plan) AfterTarget() int {
	n := 0
	for _, m := range p.Modules {
		n += m.AfterTarget
	}

	return n
}

// TailPlan is the tail of a plan.
type TailPlan struct {
	Objects []*FilePlan `json:"objects,omitempty"`
}

// Empty reports whether the plan changes nothing.
func (p *Plan) Empty() bool {
	for _, m := range p.Modules {
		if !m.noop() {
			return false
		}
	}

	return true
}

// noop reports whether the module plan runs and records nothing.
func (m *ModulePlan) noop() bool {
	return m.Action == ActionMigrate && len(m.Migrations) == 0
}

// ModulePlan is the plan of one module.
type ModulePlan struct {
	Name      string       `json:"name"`
	Installed bool         `json:"installed"`
	Action    ModuleAction `json:"action"`
	// Schema are the schema objects of a bootstrapped module before the tail, in
	// order: passive objects and triggers.
	Schema     []*FilePlan      `json:"schema,omitempty"`
	Migrations []*MigrationPlan `json:"migrations,omitempty"`
	// Objects explain the schema objects of a bootstrapped module (Explain), in name
	// order; nil without schema.lock.
	Objects []*ObjectPlan `json:"objects,omitempty"`
	// AppliedWithoutFile are the applied versions of an installed module that have no file: a
	// warning, never a refusal (rolling an application back to its previous release).
	AppliedWithoutFile []WithoutFile `json:"applied_without_file,omitempty"`
	// AfterTarget is the number of pending migrations later than Plan.To: not run.
	AfterTarget int `json:"after_target,omitempty"`

	hasSchema bool // a bootstrapped module with schema files: recorded after the tail
	// checkAfter: an adopted module with migrations to execute, compared with
	// schema.lock after them and recorded installed only then.
	checkAfter bool
}

// RunStep is a journal event of the run as the document of the CLI shows it.
type RunStep struct {
	Module  string `json:"module"`
	Version int64  `json:"version"`
	File    string `json:"file,omitempty"`
	Action  string `json:"action"`
	// Outcome is applied, failed or unknown (state.Unknown: the statement may have run).
	Outcome    string `json:"outcome"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

// WithoutFile is an applied version without its migration file: newer than every file
// of the module (an older release over a newer database), or missing from the middle of
// its history (a lost file).
type WithoutFile struct {
	Version        int64  `json:"version"`
	File           string `json:"file"`
	NewerThanFiles bool   `json:"newer_than_files,omitempty"`
}

// withoutFile returns the applied versions of m that have no file, ascending (version 0,
// the bootstrap marker, is not a migration).
func withoutFile(m *Module, ms *state.ModuleState) []WithoutFile {
	files := make(map[int64]bool, len(m.Migrations))
	var newest int64
	for _, mig := range m.Migrations {
		files[mig.Version] = true
		newest = max(newest, mig.Version)
	}
	var out []WithoutFile
	for _, v := range ms.AppliedVersions() {
		if !files[v] {
			out = append(out, WithoutFile{Version: v, File: ms.Latest[v].File, NewerThanFiles: v > newest})
		}
	}

	return out
}

// ObjectPlan explains an object of schema.lock: its order class and why, where it is
// in the order and why, and the objects it references with the kind of reference.
type ObjectPlan struct {
	Name  string `json:"name"`
	Class string `json:"class"`
	Why   string `json:"why"`
	// Position is the place of the object in the plan: "<n>" in the module, "tail <n>",
	// or "skipped"; Reason says why it is there.
	Position string            `json:"position"`
	Reason   string            `json:"reason"`
	After    map[string]string `json:"after,omitempty"`
}

// FilePlan is the schema file of an object. SQL is the prepared text it is executed from;
// Source the text of the file, placeholders as written (to show without values).
type FilePlan struct {
	Module string `json:"module"`
	Object string `json:"object"`
	Path   string `json:"path"`
	Class  string `json:"class"`
	// Skipped by tag (SkipTags): the object has a skipped tag or references a skipped
	// object.
	Skipped bool   `json:"skipped,omitempty"`
	SQL     string `json:"-"`
	Source  string `json:"-"`

	// level is the level of the object in the dependency graph of its group (a module's
	// part, the tail): 1 + the highest level of the objects of the group it references.
	level int
}

// MigrationPlan is a migration executed or recorded. SQL is set for executed ones;
// Source is the text of the file, placeholders as written.
type MigrationPlan struct {
	Version int64  `json:"version"`
	Path    string `json:"path"`
	Step    Step   `json:"step"`
	// Aliases are the names of the migration in the previous migrator
	// (-- +modhouse alias).
	Aliases []string `json:"aliases,omitempty"`
	// Destructive are the statements of Up that destroy data, of a migration to execute
	// (rule destructive_change; install does not refuse them).
	Destructive []Destruction `json:"destructive,omitempty"`
	SQL         string        `json:"-"`
	Source      string        `json:"-"`

	checksum string
}

// RollbackPlan lists the versions Rollback rolls back, newest first.
type RollbackPlan struct {
	Steps []*RollbackStep `json:"steps"`
}

// Empty reports whether nothing is rolled back.
func (p *RollbackPlan) Empty() bool { return len(p.Steps) == 0 }

// RollbackStep is one version to roll back. SQL is the prepared content as applied;
// its Down section runs. Source is the content as applied, placeholders as written.
type RollbackStep struct {
	Module  string `json:"module"`
	Version int64  `json:"version"`
	File    string `json:"file"`
	SQL     string `json:"-"`
	Source  string `json:"-"`

	checksum string
}

// ReapplyPlan is what Reapply does: Down of the version as applied, Up of the current
// file.
type ReapplyPlan struct {
	Down *RollbackStep  `json:"down"`
	Up   *MigrationPlan `json:"up"`
}
