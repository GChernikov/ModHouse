// Package rules implements the static validation rules (docs/DESIGN.md, "Validation
// rules"). Rules work on the loaded project only; they never touch a database.
package rules

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/kind"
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

// String is the violation as the CLI prints it: where, what, [rule].
func (v Violation) String() string {
	switch {
	case v.Path != "" && v.Line > 0:
		return fmt.Sprintf("%s:%d: %s [%s]", v.Path, v.Line, v.Message, v.Rule)
	case v.Path != "":
		return fmt.Sprintf("%s: %s [%s]", v.Path, v.Message, v.Rule)
	case v.Module != "":
		return fmt.Sprintf("module %s: %s [%s]", v.Module, v.Message, v.Rule)
	default:
		return fmt.Sprintf("%s [%s]", v.Message, v.Rule)
	}
}

// Rule is a static check of the project.
type Rule interface {
	// Name is the identifier used in configuration and output.
	Name() string
	// Check returns all violations found. Violations of modules that are not selected
	// and violations in files of objects exempt from the rule (policies) are dropped by
	// Run.
	Check(c *Context) []Violation
}

// Context is the input of a rule.
type Context struct {
	Project  *project.Project
	Policies []project.Policy // default and configured policies
	Cluster  bool             // cluster topology
	Vars     envsub.Lookup    // values for ${NAME}; nil means none are defined
	// Selected limits reported violations to these modules; nil means all.
	Selected map[string]bool
	// Base is the project at the base ref for migration_order,
	// alter_of_templated_object, rename_of_view_source and materialize_after_add; nil
	// skips them.
	Base *project.Project
	// DatabaseVar is the variable of the project's database (dump.database_var): not a
	// value schema refresh carries (alter_of_templated_object).
	DatabaseVar string
	// StateTables are the names of modhouse's state tables: no schema object may take one.
	StateTables []string
	// Naming are the name patterns by kind, role and engine (after the module prefix);
	// rule naming checks nothing without them.
	Naming project.Naming
	// Streaming reports whether a table engine is a lazy streaming engine (graph in
	// modhouse.yaml); rule one_view_per_stream, and the role stream of rule naming, see
	// nothing without it.
	Streaming func(engine string) bool
	// StreamingEngines are the names of the streaming engines (no patterns): rule naming
	// expands the {engine} of the pattern of role stream with each of them to refuse a
	// name such as kafka_x on a table that is not a stream.
	StreamingEngines []string
	// Layers are the layers of rule layer_order and of the model checks.
	Layers project.Layers
	// Params are the parameters of the rules, by rule (modhouse.yaml rules.<name>).
	Params map[string]map[string]any

	stmts map[string][]sqlfile.Statement
	model *model
	notes []string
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

// Creates returns the recognized CREATE statements of a file: of a modeled kind, or of
// any kind when they create the object named by the file.
func (c *Context) Creates(f *project.File) []sqlfile.Create {
	var out []sqlfile.Create
	for _, s := range c.Statements(f) {
		if cr, ok := sqlfile.ParseCreateOf(s, f.Stem()); ok {
			out = append(out, cr)
		}
	}

	return out
}

// SchemaFile is a schema file with its module.
type SchemaFile struct {
	Module *project.Module
	File   *project.File
}

// SchemaFiles lists the schema files of all modules.
func (c *Context) SchemaFiles() []SchemaFile {
	var out []SchemaFile
	for _, m := range c.Project.Modules {
		for _, f := range m.Schema {
			out = append(out, SchemaFile{Module: m, File: f})
		}
	}

	return out
}

// Kind returns the kind and engine of the object of a schema file: from its schema.lock
// entry (the engine of the DDL as the server prints it), from the source when the lock
// has none.
func (c *Context) Kind(sf SchemaFile) (string, string) {
	creates := c.Creates(sf.File)
	if len(creates) == 0 {
		return kind.Other, ""
	}
	k, engine := sqlfile.Source(creates[0], string(sf.File.Content))
	if l := sf.Module.Lock; l != nil {
		if o, ok := l.Objects[creates[0].Name]; ok {
			k = o.Kind
			if e := sqlfile.ScanRefs(o.DDL).Engine; e != "" && k == kind.Table {
				engine = e
			}
		}
	}

	return k, engine
}

// Effect returns what the policies say about the object of a schema file.
func (c *Context) Effect(sf SchemaFile) project.Effect {
	k, engine := c.Kind(sf)

	return project.Apply(c.Policies, k, engine)
}

// ProjectErrors returns the checks of what is certain to fail or to give a wrong result
// (docs/DESIGN.md, "Validation rules"): they always run and have no settings.
func ProjectErrors() []Rule {
	return []Rule{sectionMarkers{}, repeatableDir{}}
}

// Builtin returns the built-in static rules of v0.1 in a fixed order.
func Builtin() []Rule {
	return []Rule{
		moduleGraph{},
		schemaLock{},
		migrationNames{},
		uniqueVersions{},
		migrationAliases{},
		migrationOrder{},
		fileObjectName{},
		modulePrefix{},
		onCluster{},
		idempotentDDL{},
		variables{},
		uniqueObjectNames{},
		noSet{},
		naming{},
		hiddenPassword{},
		alterOfTemplatedObject{},
		oneViewPerStream{},
		renameOfViewSource{},
		materializeAfterAdd{},
		layerOrder{},
	}
}

// Optional returns the built-in rules that are off by default and turned on in
// modhouse.yaml (the model checks, docs/research/DWH_LAYERS.md), in a fixed order.
func Optional() []Rule {
	return []Rule{
		aggregateTarget{},
		streamConsumed{},
		rawSingleWriter{},
		singleWriter{},
		forbiddenNames{},
		unreadObjects{},
		rawRetention{},
		streamErrors{},
		publicDocumented{},
		publicTested{},
		publicContract{},
	}
}

// Run executes the rules, drops violations of unselected modules and of files whose
// object is exempt from the rule, and sorts the rest by path, line, rule and message.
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

// exemptions maps the path of every schema file to the effect of the policies.
func (c *Context) exemptions() map[string]project.Effect {
	out := make(map[string]project.Effect)
	for _, sf := range c.SchemaFiles() {
		out[sf.File.Path] = c.Effect(sf)
	}

	return out
}
