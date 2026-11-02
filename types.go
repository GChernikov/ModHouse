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
