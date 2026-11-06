package modhouse

import (
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
)

// Project model, read from the modules fs.FS (docs/spec/MODULE_FORMAT.md).
type (
	Project    = project.Project
	Module     = project.Module
	PhaseDir   = project.PhaseDir
	File       = project.File
	Migration  = project.Migration
	Layout     = project.Layout
	Visibility = project.Visibility
)

// Phase is a phase definition: name, tags, rule exemptions and replica placement.
type Phase = project.Phase

// Replicas tells where the objects of a phase exist in cluster topology.
type Replicas = project.Replicas

const (
	ReplicasAll = project.ReplicasAll
	ReplicasOne = project.ReplicasOne
)

// DefaultPhases returns the phases used when none are configured.
func DefaultPhases() []Phase { return project.DefaultPhases() }

// Validation: a Rule checks the project and reports Violations.
type (
	Rule        = rules.Rule
	RuleContext = rules.Context
	Violation   = rules.Violation
)

// ValidationReport is the result of Validate.
type ValidationReport struct {
	// Modules are the checked modules in install order.
	Modules    []string    `json:"modules"`
	Violations []Violation `json:"violations"`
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
	// ActionBootstrap installs a module that is not installed: schema/ phases, then the
	// migrations are recorded (or, for a module without schema/, executed).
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
}

// Empty reports whether the plan changes nothing.
func (p *Plan) Empty() bool {
	for _, m := range p.Modules {
		if m.Action != ActionMigrate || len(m.Migrations) > 0 || len(m.Repeatables) > 0 {
			return false
		}
	}

	return true
}

// ModulePlan is the plan of one module.
type ModulePlan struct {
	Name        string            `json:"name"`
	Installed   bool              `json:"installed"`
	Action      ModuleAction      `json:"action"`
	Schema      []*PhasePlan      `json:"schema,omitempty"`
	Migrations  []*MigrationPlan  `json:"migrations,omitempty"`
	Repeatables []*RepeatablePlan `json:"repeatables,omitempty"`
	// Objects explain the schema objects of a bootstrapped module (Explain), in name
	// order; nil without schema.lock.
	Objects []*ObjectPlan `json:"objects,omitempty"`
}

// ObjectPlan explains an object of schema.lock: its order class and why, and the
// objects it references with the kind of reference.
type ObjectPlan struct {
	Name  string            `json:"name"`
	Class string            `json:"class"`
	Why   string            `json:"why"`
	After map[string]string `json:"after,omitempty"`
}

// PhasePlan is a schema phase directory applied by bootstrap.
type PhasePlan struct {
	Phase   string      `json:"phase"`
	Dir     string      `json:"dir"`
	Skipped bool        `json:"skipped,omitempty"` // skipped by tag
	Files   []*FilePlan `json:"files"`
}

// FilePlan is a schema file. SQL is the text given to goose.
type FilePlan struct {
	Path string `json:"path"`
	SQL  string `json:"-"`
}

// MigrationPlan is a migration executed or recorded. SQL is set for executed ones.
type MigrationPlan struct {
	Version int64  `json:"version"`
	Path    string `json:"path"`
	Step    Step   `json:"step"`
	SQL     string `json:"-"`

	content  string
	checksum string
}

// RepeatablePlan is a changed repeatable executed or recorded.
type RepeatablePlan struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Step Step   `json:"step"`
	SQL  string `json:"-"`

	checksum string
}

// RollbackPlan lists the versions Rollback rolls back, newest first.
type RollbackPlan struct {
	Steps []*RollbackStep `json:"steps"`
}

// RollbackStep is one version to roll back. SQL is the prepared content as applied;
// its Down section runs.
type RollbackStep struct {
	Module  string `json:"module"`
	Version int64  `json:"version"`
	File    string `json:"file"`
	SQL     string `json:"-"`

	content  string
	checksum string
}

// ReapplyPlan is what Reapply does: Down of the version as applied, Up of the current
// file, then the changed repeatables of the module.
type ReapplyPlan struct {
	Down        *RollbackStep     `json:"down"`
	Up          *MigrationPlan    `json:"up"`
	Repeatables []*RepeatablePlan `json:"repeatables,omitempty"`
}
