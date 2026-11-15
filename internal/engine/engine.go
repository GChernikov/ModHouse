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

	"github.com/gchernikov/modhouse/internal/ddl"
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
	settings, err := state.DDLSettings(o.topology.IsCluster(), o.topology.Settings)
	if err != nil {
		return nil, err
	}
	o.ddlSettings = settings
	for _, r := range o.dump.Replace {
		rule, err := ddl.CompileRule(r.Pattern, r.Replacement)
		if err != nil {
			return nil, err
		}
		o.dumpRules = append(o.dumpRules, rule)
	}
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

// Validate runs the enabled static rules (no database). Selection errors (unknown
// module) and loading errors are returned as errors; rule findings are in the report.
func (e *Engine) Validate(_ context.Context, opts ...RunOption) (*ValidationReport, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}

	return e.validate(p, newRunOptions(opts))
}

func (e *Engine) validate(p *Project, ro runOptions) (*ValidationReport, error) {
	selected, order, err := selectModules(p, ro.modules)
	if err != nil {
		return nil, err
	}

	c := &rules.Context{
		Project:     p,
		Policies:    e.opts.policies,
		Cluster:     e.opts.topology.IsCluster(),
		Selected:    selected,
		StateTables: e.opts.tables.Names(),
		Naming:      e.opts.naming,
		DatabaseVar: e.opts.dump.DatabaseVar,
		Streaming:   e.opts.classes.Streaming,
		StreamingEngines: slices.DeleteFunc(append(DefaultStreamingEngines(), e.opts.graph.StreamingEngines...),
			func(s string) bool { return strings.ContainsAny(s, "*?[") }),
	}
	if e.opts.vars != nil {
		c.Vars = e.opts.vars.LookupVar
	}
	if ro.base != nil {
		if c.Base, err = loader.Load(ro.base, loader.Options{RootName: e.opts.rootName}); err != nil {
			return nil, fmt.Errorf("load base ref: %w", err)
		}
	}

	rs := e.rules()
	if ro.sourceOrder {
		rs = slices.DeleteFunc(rs, func(r rules.Rule) bool { return r.Name() == project.RuleSchemaLock })
	}

	return &ValidationReport{Modules: order, Violations: rules.Run(c, rs)}, nil
}

// RuleEnabled reports whether the rule name is not turned off with DisableRules; the
// database-level rules (layer_dependencies) are run by modtest.
func (e *Engine) RuleEnabled(name string) bool { return !e.opts.disabled[name] }

// rules returns the enabled built-in rules.
func (e *Engine) rules() []rules.Rule {
	var out []rules.Rule
	for _, r := range rules.Builtin() {
		if !e.opts.disabled[r.Name()] {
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

// StateTables returns the names of the state tables.
func (e *Engine) StateTables() StateTables { return e.opts.tables }
