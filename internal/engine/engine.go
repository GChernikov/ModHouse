package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/graph"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// Engine runs modhouse operations for one project and one database.
type Engine struct {
	db   *sql.DB
	fsys fs.FS
	opts options
	// redact holds the values of the variables substituted in the SQL the Engine
	// prepared, hidden in the errors of the server.
	redact sqlfile.Redactor
}

// New creates an Engine for the modules in fsys. db may be nil for operations that
// need no database (Validate, Load).
func New(db *sql.DB, fsys fs.FS, opts ...Option) (*Engine, error) {
	if fsys == nil {
		return nil, ErrNilFS
	}
	o := defaultOptions()
	for _, opt := range opts {
		opt(&o)
	}
	settings, err := state.DDLSettings(o.topology.IsCluster(), o.topology.Replicated, o.topology.Settings)
	if err != nil {
		return nil, err
	}
	o.ddlSettings = settings
	for _, p := range append(slices.Clone(o.graph.PassiveEngines), o.graph.StreamingEngines...) {
		if _, err := path.Match(p, ""); err != nil {
			return nil, fmt.Errorf("graph: engine pattern %q: %w", p, err)
		}
	}
	o.classes = o.classConfig()

	return &Engine{db: db, fsys: fsys, opts: o}, nil
}

// Load reads the project.
func (e *Engine) Load() (*Project, error) {
	return loader.Load(e.fsys, loader.Options{RootName: e.opts.rootName})
}

// Lint runs the project errors and the rules whose level is not disabled (no
// database). Selection errors (unknown module) and loading errors are returned as
// errors; rule findings are in the report.
func (e *Engine) Lint(_ context.Context, opts ...RunOption) (*ValidationReport, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}

	return e.validate(p, newRunOptions(opts), withRules)
}

// LintSchema checks the current model without reading native migrations or
// tests. It shares the schema rules with Lint, but does not check migration
// history, test layout or database-backed rules. A base ref is not needed:
// these checks describe the current model, not a migration transition.
func (e *Engine) LintSchema(_ context.Context, opts ...RunOption) (*ValidationReport, error) {
	p, err := loader.Load(e.fsys, loader.Options{RootName: e.opts.rootName, SkipMigrations: true, SkipTests: true})
	if err != nil {
		return nil, err
	}

	return e.validate(p, newRunOptions(opts), schemaRules)
}

// ruleSet is what validate runs besides the project errors (Lint, begin).
type ruleSet uint8

const (
	// projectErrorsOnly: only the project errors (install and every command that
	// changes the database: rules never stop a deploy).
	projectErrorsOnly ruleSet = iota
	// withRules: the rules whose level is not disabled too (lint, check).
	withRules
	// schemaRules: only the static checks of the current model.
	schemaRules
)

func (e *Engine) validate(p *Project, ro runOptions, set ruleSet) (*ValidationReport, error) {
	selected, order, err := selectModules(p, ro.modules)
	if err != nil {
		return nil, err
	}

	c := e.rulesContext(p)
	c.Selected = selected
	if e.opts.vars != nil {
		c.Vars = e.opts.vars.LookupVar
	}
	if ro.base != nil && set != schemaRules {
		c.Base, err = loader.Load(ro.base, loader.Options{RootName: e.opts.rootName})
		switch {
		case errors.Is(err, ErrNoModules):
			c.Base = &Project{} // the change that adds the first modules: every one is new
		case err != nil:
			return nil, fmt.Errorf("load base ref: %w", err)
		}
	}

	rs := e.rules(set)
	if ro.sourceOrder {
		rs = slices.DeleteFunc(rs, func(r rules.Rule) bool { return r.Name() == project.RuleSchemaLock })
	}

	vs := rules.Run(c, rs)

	return &ValidationReport{Modules: order, Violations: vs, Notes: c.Notes()}, nil
}

// rulesContext is the input of the rules for the project p.
func (e *Engine) rulesContext(p *Project) *rules.Context {
	return &rules.Context{
		Project:     p,
		Cluster:     e.opts.topology.IsCluster(),
		Replicated:  e.opts.topology.Replicated,
		StateTable:  DefaultStateTables().Like,
		Naming:      e.opts.naming,
		Layers:      e.opts.layers,
		Params:      e.opts.ruleParams,
		Levels:      e.opts.levels,
		DatabaseVar: e.opts.dump.DatabaseVar,
		Streaming:   e.opts.classes.Streaming,
		StreamingEngines: slices.DeleteFunc(append(DefaultStreamingEngines(), e.opts.graph.StreamingEngines...),
			func(s string) bool { return strings.ContainsAny(s, "*?[") }),
	}
}

// RuleEnabled reports whether the level of the rule is not disabled; the
// database-level rule module_dependencies is run by modtest.
func (e *Engine) RuleEnabled(name string) bool { return e.level(name) != LevelDisabled }

// RuleLevel returns the level of a rule: set by the project, else the default.
func (e *Engine) RuleLevel(name string) RuleLevel { return e.level(name) }

// level is the level of a rule: set by the project, else the default.
func (e *Engine) level(name string) RuleLevel {
	if l, ok := e.opts.levels[name]; ok {
		return l
	}

	return rules.DefaultLevel(name)
}

// RuleParams returns the parameters of a rule (modhouse.yaml rules.<name>).
func (e *Engine) RuleParams(name string) map[string]any { return maps.Clone(e.opts.ruleParams[name]) }

// PublicObjects returns the objects of the public layers of the project (layers), with
// their module, by the schema.lock files (rule public_contract).
func (e *Engine) PublicObjects() (map[string]string, error) {
	p, err := loader.Load(e.fsys, loader.Options{RootName: e.opts.rootName, SkipMigrations: true, SkipTests: true})
	if err != nil {
		return nil, err
	}

	return e.rulesContext(p).PublicObjects(), nil
}

// rules returns the project errors and, withRules, the rules whose level is not
// disabled.
func (e *Engine) rules(set ruleSet) []rules.Rule {
	var out []rules.Rule
	for _, r := range rules.ProjectErrors() {
		if !e.opts.skip[r.Name()] {
			out = append(out, r)
		}
	}
	var optional []rules.Rule
	switch set {
	case withRules:
		optional = rules.All()
	case schemaRules:
		optional = rules.SchemaRules()
	case projectErrorsOnly:
	}
	for _, r := range optional {
		if e.level(r.Name()) != LevelDisabled {
			out = append(out, r)
		}
	}

	return out
}

// selectModules returns the selected modules with their dependencies (nil set = all)
// and their install order. On a dependency cycle the order falls back to name order;
// the cycle itself is reported by rule module_graph.
func selectModules(p *Project, names []string) (map[string]bool, []string, error) {
	g := graph.Modules(p)
	var selected map[string]bool
	if len(names) > 0 {
		selected = g.Closure(names...)
	}
	order, err := InstallOrder(p, names...)
	var unknown *UnknownModuleError
	switch {
	case errors.As(err, &unknown):
		return nil, nil, err
	case err != nil:
		order = slices.DeleteFunc(slices.Sorted(maps.Keys(g)), func(n string) bool {
			return selected != nil && !selected[n]
		})
	}

	return selected, order, nil
}

// InstallOrder returns the modules of the project (or the given ones with their
// dependencies) in install order: dependencies first, ties broken by name.
func InstallOrder(p *Project, modules ...string) ([]string, error) {
	g := graph.Modules(p)
	for _, n := range modules {
		if _, ok := g[n]; !ok {
			return nil, &UnknownModuleError{Name: n}
		}
	}
	order, err := g.Sort()
	if err != nil {
		return nil, err
	}
	if len(modules) == 0 {
		return order, nil
	}
	selected := g.Closure(modules...)

	return slices.DeleteFunc(order, func(n string) bool { return !selected[n] }), nil
}
