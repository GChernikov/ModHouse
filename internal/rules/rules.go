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
	Level   Level  `json:"level"`
	Module  string `json:"module,omitempty"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// String is the violation as the CLI prints it: where, what, [rule]; a warning says so
// before what.
func (v Violation) String() string {
	if v.Level == LevelWarning {
		v.Message = "warning: " + v.Message
	}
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
	// and violations in files of objects exempt from the rule (allow of objects in
	// module.yaml) are dropped by Run.
	Check(c *Context) []Violation
}

// Context is the input of a rule.
type Context struct {
	Project *project.Project
	Cluster bool // cluster topology (cluster or replicated)
	// Replicated is the replicated topology (a database with engine Replicated).
	Replicated bool
	Vars       envsub.Lookup // values for ${NAME}; nil means none are defined
	// Selected limits reported violations to these modules; nil means all.
	Selected map[string]bool
	// Base is the project at the base ref for migration_order, rename_of_view_source and
	// materialize_after_add; nil skips them.
	Base *project.Project
	// DatabaseVar is the variable of the project's database (dump.database_var): not a
	// value schema refresh carries (placeholder_place).
	DatabaseVar string
	// StateTable returns the state table of modhouse a name is like, in any case (the
	// generations of the lock of a single server too): no schema object may take one. Nil
	// means none.
	StateTable func(name string) (string, bool)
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
	// Levels are the levels the project sets, by rule; the others have DefaultLevel.
	Levels map[string]Level

	stmts  map[string][]sqlfile.Statement
	allows map[string][]sqlfile.Statement // statements with exceptions, by path
	model  *model
	notes  []string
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

// Effect returns what modhouse knows of the object of a schema file besides its DDL
// (project.EffectOf): the built-in defaults, its folders, the objects of its module.
func (c *Context) Effect(sf SchemaFile) project.Effect {
	k, engine := c.Kind(sf)

	return project.EffectOf(sf.Module, sf.File.Stem(), k, engine, sf.Module.SchemaPath(sf.File), c.Replicated)
}

// Level is what a violation of a rule does (docs/DESIGN.md, "Validation rules"): an
// error fails lint and check, a warning is reported only, a disabled rule does not run.
// A project error is always an error.
type Level string

const (
	LevelError    Level = "error"
	LevelWarning  Level = "warning"
	LevelDisabled Level = "disabled"
)

// Levels are the levels a rule may have.
var Levels = []Level{LevelError, LevelWarning, LevelDisabled}

// ProjectErrors returns the checks of what is certain to fail or to give a wrong result
// (docs/DESIGN.md, "Validation rules"): they always run, before any change, and have no
// settings.
func ProjectErrors() []Rule {
	return []Rule{
		sectionMarkers{},
		unclosedQuoteOrComment{},
		moduleGraph{},
		schemaLock{},
		migrationNames{},
		uniqueVersions{},
		migrationAliases{},
		fileObjectName{},
		modulePrefix{},
		variables{},
		uniqueObjectNames{},
		noSet{},
		moduleObjects{},
	}
}

// IsRule reports whether name is a rule with a level (All, or the database-level
// module_dependencies).
func IsRule(name string) bool {
	return name == project.RuleModuleDependencies ||
		slices.ContainsFunc(All(), func(r Rule) bool { return r.Name() == name })
}

// IsProjectError reports whether name is a project error.
func IsProjectError(name string) bool {
	return slices.ContainsFunc(ProjectErrors(), func(r Rule) bool { return r.Name() == name })
}

// All returns the rules with a level (everything but the project errors) in a fixed
// order; lint runs those whose level is not disabled.
func All() []Rule {
	return []Rule{
		migrationOrder{},
		schemaLockCurrent{},
		destructiveChange{},
		moduleVisibility{},
		noForeignWrites{},
		onCluster{},
		idempotentDDL{},
		nonIdempotentStatement{},
		hiddenSecret{},
		placeholderPlace{},
		fileEncoding{},
		emptyMigration{},
		testLayout{},
		renameOfViewSource{},
		materializeAfterAdd{},
		oneViewPerStream{},
		mvOnReplaceRMV{},
		duplicateStreamGroup{},
		dictQueryQualified{},
		naming{},
		layerOrder{},
		aggregateTarget{},
		streamConsumed{},
		singleWriter{},
		unreadObjects{},
		streamErrors{},
		publicDocumented{},
		publicTested{},
		publicContract{},
		downRoundtrip{},
	}
}

// SchemaRules returns the configurable static checks of a current schema.
// Mixed rules (e.g. module_visibility) see only the schema in a schema-only
// project. Migration transitions, tests and database-backed checks are not
// part of this validation; absence of migrations must not imply they passed.
func SchemaRules() []Rule {
	return slices.DeleteFunc(All(), func(r Rule) bool {
		switch r.(type) {
		case migrationOrder, schemaLockCurrent, destructiveChange, emptyMigration,
			testLayout, renameOfViewSource, materializeAfterAdd, publicTested, publicContract, downRoundtrip:
			return true
		default:
			return false
		}
	})
}

// defaultLevels are the levels of the rules a project does not set: an error for what
// breaks a deploy or another module, a warning for what is often right, disabled for
// the data model, which a project turns on. module_dependencies is run by modhouse test.
var defaultLevels = map[string]Level{
	"migration_order":              LevelError,
	"schema_lock_current":          LevelError,
	"destructive_change":           LevelError,
	"module_visibility":            LevelError,
	"no_foreign_writes":            LevelError,
	project.RuleOnCluster:          LevelError,
	"idempotent_ddl":               LevelError,
	"test_layout":                  LevelError,
	"hidden_secret":                LevelError,
	"placeholder_place":            LevelError,
	"rename_of_view_source":        LevelError,
	"mv_on_replace_rmv":            LevelError,
	project.RuleModuleDependencies: LevelError,
	"non_idempotent_statement":     LevelWarning,
	"materialize_after_add":        LevelWarning,
	"one_view_per_stream":          LevelWarning,
	"file_encoding":                LevelWarning,
	"empty_migration":              LevelWarning,
	"duplicate_stream_group":       LevelWarning,
	"dict_query_qualified":         LevelWarning,
	"down_roundtrip":               LevelWarning,
}

// DefaultLevel returns the level of a rule a project does not set.
func DefaultLevel(name string) Level {
	if l, ok := defaultLevels[name]; ok {
		return l
	}

	return LevelDisabled
}

// Run executes the rules, drops violations of unselected modules and of files whose
// object is exempt from the rule, gives the rest the level of their rule (Context.Level)
// and sorts them by path, line, rule and message.
func Run(c *Context, rules []Rule) []Violation {
	exempt := c.exemptions()
	var out []Violation
	for _, r := range rules {
		for _, v := range r.Check(c) {
			if v.Rule == "" {
				v.Rule = r.Name()
			}
			v.Level = c.level(v.Rule)
			if c.Selected != nil && v.Module != "" && !c.Selected[v.Module] {
				continue
			}
			if p, ok := exempt[v.Path]; ok && p.Allows(v.Rule) {
				continue
			}
			if !IsProjectError(v.Rule) && c.allowed(v) {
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

// level is the level of a violation of the rule: error for a project error, else the
// level of the project (Context.Level), else the default.
func (c *Context) level(rule string) Level {
	if IsProjectError(rule) {
		return LevelError
	}
	if l := c.Levels[rule]; l != "" {
		return l
	}

	return DefaultLevel(rule)
}

// allowed reports whether an exception of the statement of a migration at the line of
// the violation allows its rule.
func (c *Context) allowed(v Violation) bool {
	if c.allows == nil {
		c.allows = make(map[string][]sqlfile.Statement)
		for _, m := range c.Project.Modules {
			for _, mig := range m.Migrations {
				for _, s := range c.Statements(&mig.File) {
					if len(s.Allow) > 0 {
						c.allows[mig.Path] = append(c.allows[mig.Path], s)
					}
				}
			}
		}
	}
	for _, s := range c.allows[v.Path] {
		if v.Line < s.Line || v.Line > s.EndLine() {
			continue
		}
		for _, a := range s.Allow {
			if slices.Contains(a.Rules, v.Rule) {
				return true
			}
		}
	}

	return false
}

// exemptions maps the path of every schema file to the effect on its object.
func (c *Context) exemptions() map[string]project.Effect {
	out := make(map[string]project.Effect)
	for _, sf := range c.SchemaFiles() {
		out[sf.File.Path] = c.Effect(sf)
	}

	return out
}
