package modhouse

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/rules"
	"github.com/gchernikov/modhouse/internal/state"
)

// Engine runs modhouse operations for one project and one database.
type Engine struct {
	db   *sql.DB
	fsys fs.FS
	opts options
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
	if _, err := state.DDLSettings(o.topology.IsCluster(), o.topology.Settings); err != nil {
		return nil, err
	}
	for _, name := range o.dump.Vars {
		if !envsub.ValidName(name) {
			return nil, fmt.Errorf("dump.vars: %w %q", ErrInvalidVarName, name)
		}
	}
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

	return &Engine{db: db, fsys: fsys, opts: o}, nil
}

// dumpVars returns dump.vars with their values from the VarSource (undefined = empty).
func (e *Engine) dumpVars() []ddl.Var {
	out := make([]ddl.Var, 0, len(e.opts.dump.Vars))
	for _, name := range e.opts.dump.Vars {
		v := ddl.Var{Name: name}
		if e.opts.vars != nil {
			v.Value, _ = e.opts.vars.LookupVar(name)
		}
		out = append(out, v)
	}

	return out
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
		StateTables: []string{e.opts.tables.Versions, e.opts.tables.Repeatables, e.opts.tables.Lock},
		Naming:      e.opts.naming,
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
		rs = slices.DeleteFunc(rs, func(r Rule) bool { return r.Name() == "schema_lock" })
	}

	return &ValidationReport{Modules: order, Violations: rules.Run(c, rs)}, nil
}

// RuleEnabled reports whether the rule name is not turned off with DisableRules; the
// database-level rules (layer_dependencies) are run by modhousetest.
func (e *Engine) RuleEnabled(name string) bool { return !e.opts.disabled[name] }

// rules returns the enabled built-in and custom rules.
func (e *Engine) rules() []Rule {
	var out []Rule
	for _, r := range slices.Concat(rules.Builtin(), e.opts.rules) {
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
	g := rules.Graph(p)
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
	g := rules.Graph(p)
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
