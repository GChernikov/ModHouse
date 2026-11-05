// Package rules implements the static validation rules (docs/DESIGN.md, "Validation
// rules"). Rules work on the loaded project only; they never touch a database.
package rules

import (
	"cmp"
	"slices"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Violation is one finding of a rule.
type Violation struct {
	Rule    string `json:"rule"`
	Module  string `json:"module,omitempty"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// Rule is a static check of the project.
type Rule interface {
	// Name is the identifier used in configuration and output.
	Name() string
	// Check returns all violations found. Violations of modules that are not selected
	// and violations in files of phases exempt from the rule are dropped by Run.
	Check(c *Context) []Violation
}

// Context is the input of a rule.
type Context struct {
	Project *project.Project
	Phases  []project.Phase // phase definitions
	Cluster bool            // cluster topology
	Vars    envsub.Lookup   // values for ${NAME}; nil means none are defined
	// Selected limits reported violations to these modules; nil means all.
	Selected map[string]bool
	// Base is the project at the base ref for migration_order; nil skips that rule.
	Base *project.Project

	stmts map[string][]sqlfile.Statement
}

// Phase returns the definition of a phase by name.
func (c *Context) Phase(name string) (project.Phase, bool) {
	for _, p := range c.Phases {
		if p.Name == name {
			return p, true
		}
	}

	return project.Phase{}, false
}

// Statements returns the parsed statements of a file (cached).
func (c *Context) Statements(f *project.File) []sqlfile.Statement {
	if c.stmts == nil {
		c.stmts = make(map[string][]sqlfile.Statement)
	}
	s, ok := c.stmts[f.Path]
	if !ok {
		s = sqlfile.Statements(string(f.Content))
		c.stmts[f.Path] = s
	}

	return s
}

// Creates returns the recognized CREATE statements of a file.
func (c *Context) Creates(f *project.File) []sqlfile.Create {
	var out []sqlfile.Create
	for _, s := range c.Statements(f) {
		if cr, ok := sqlfile.ParseCreate(s); ok {
			out = append(out, cr)
		}
	}

	return out
}

// SchemaFile is a schema file with its phase.
type SchemaFile struct {
	Module *project.Module
	Dir    *project.PhaseDir
	File   *project.File
}

// SchemaFiles lists the schema files of all modules in valid phase directories.
func (c *Context) SchemaFiles() []SchemaFile {
	var out []SchemaFile
	for _, m := range c.Project.Modules {
		for _, d := range m.Phases {
			if !d.Valid {
				continue
			}
			for _, f := range d.Files {
				out = append(out, SchemaFile{Module: m, Dir: d, File: f})
			}
		}
	}

	return out
}

// Builtin returns the built-in static rules of v0.1 in a fixed order.
func Builtin() []Rule {
	return []Rule{
		moduleGraph{},
		phaseDirs{},
		migrationNames{},
		uniqueVersions{},
		migrationOrder{},
		fileObjectName{},
		modulePrefix{},
		onCluster{},
		idempotentDDL{},
		variables{},
		uniqueObjectNames{},
		noSet{},
	}
}

// Run executes the rules, drops violations of unselected modules and of files whose
// phase is exempt from the rule, and sorts the rest by path, line, rule and message.
func Run(c *Context, rules []Rule) []Violation {
	exempt := c.exemptions()
	var out []Violation
	for _, r := range rules {
		for _, v := range r.Check(c) {
			if v.Rule == "" {
				v.Rule = r.Name()
			}
			if c.Selected != nil && v.Module != "" && !c.Selected[v.Module] {
				continue
			}
			if p, ok := exempt[v.Path]; ok && p.Exempts(v.Rule) {
				continue
			}
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(a, b Violation) int {
		return cmp.Or(
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Rule, b.Rule),
			cmp.Compare(a.Message, b.Message),
		)
	})

	return slices.Compact(out)
}

// exemptions maps the path of every schema file to its phase definition.
func (c *Context) exemptions() map[string]project.Phase {
	out := make(map[string]project.Phase)
	for _, sf := range c.SchemaFiles() {
		if p, ok := c.Phase(sf.Dir.Phase); ok {
			out[sf.File.Path] = p
		}
	}

	return out
}
