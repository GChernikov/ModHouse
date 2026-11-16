package engine

import (
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
)

// Project model, read from the modules fs.FS (docs/spec/MODULE_FORMAT.md).
type (
	Project    = project.Project
	Module     = project.Module
	File       = project.File
	Migration  = project.Migration
	Layout     = project.Layout
	Visibility = project.Visibility
)

// Replicas tells where an object exists in cluster topology.
type Replicas = project.Replicas

const (
	ReplicasAll = project.ReplicasAll
	ReplicasOne = project.ReplicasOne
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

// ValidationReport is the result of Validate.
type ValidationReport struct {
	// Modules are the checked modules in install order.
	Modules    []string    `json:"modules"`
	Violations []Violation `json:"violations"`
	// Notes are what the rules could not check and why (e.g. references the server did
	// not confirm); not violations.
	Notes []string `json:"notes,omitempty"`
}

// OK reports whether there are no violations.
func (r *ValidationReport) OK() bool { return len(r.Violations) == 0 }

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

// Step tells whether a migration or repeatable is executed or only recorded.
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
	// bootstrapped modules and what references them, then the repeatables that write
	// data. A bootstrapped module is recorded installed once the tail is done.
	Tail *TailPlan `json:"tail,omitempty"`
}

// TailPlan is the tail of a plan.
type TailPlan struct {
	Objects     []*FilePlan       `json:"objects,omitempty"`
	Repeatables []*RepeatablePlan `json:"repeatables,omitempty"`
}

// Empty reports whether the plan changes nothing.
func (p *Plan) Empty() bool {
	if p.Tail != nil && len(p.Tail.Repeatables) > 0 {
		return false
	}
	for _, m := range p.Modules {
		if !m.noop() {
			return false
		}
	}

	return true
}

// noop reports whether the module plan runs and records nothing.
func (m *ModulePlan) noop() bool {
	return m.Action == ActionMigrate && len(m.Migrations) == 0 && len(m.Repeatables) == 0
}

// ModulePlan is the plan of one module.
type ModulePlan struct {
	Name      string       `json:"name"`
	Installed bool         `json:"installed"`
	Action    ModuleAction `json:"action"`
	// Schema are the schema objects of a bootstrapped module before the tail, in
	// order: passive objects and triggers.
	Schema      []*FilePlan       `json:"schema,omitempty"`
	Migrations  []*MigrationPlan  `json:"migrations,omitempty"`
	Repeatables []*RepeatablePlan `json:"repeatables,omitempty"`
	// Objects explain the schema objects of a bootstrapped module (Explain), in name
	// order; nil without schema.lock.
	Objects []*ObjectPlan `json:"objects,omitempty"`

	hasSchema bool // a bootstrapped module with schema files: recorded after the tail
	// checkAfter: an adopted module with migrations to execute, compared with
	// schema.lock after them and recorded installed only then.
	checkAfter bool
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
	SQL     string   `json:"-"`
	Source  string   `json:"-"`

	checksum string
}

// RepeatablePlan is a changed repeatable executed or recorded. SQL is set for executed
// ones; Source is the text of the file, placeholders as written.
type RepeatablePlan struct {
	Module string `json:"module,omitempty"` // set in the tail
	Name   string `json:"name"`
	Path   string `json:"path"`
	Step   Step   `json:"step"`
	SQL    string `json:"-"`
	Source string `json:"-"`

	checksum string
	writes   bool // writes data: runs in the tail
}

// RollbackPlan lists the versions Rollback rolls back, newest first.
type RollbackPlan struct {
	Steps []*RollbackStep `json:"steps"`
}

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
// file, then the changed repeatables of the module.
type ReapplyPlan struct {
	Down        *RollbackStep     `json:"down"`
	Up          *MigrationPlan    `json:"up"`
	Repeatables []*RepeatablePlan `json:"repeatables,omitempty"`
}
