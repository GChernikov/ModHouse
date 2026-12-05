package rules

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/graph"
	"github.com/gchernikov/modhouse/internal/project"
)

// moduleGraph: duplicate module names, unknown dependencies, cycles.
type moduleGraph struct{}

func (moduleGraph) Name() string { return "module_graph" }

func (moduleGraph) Check(c *Context) []Violation {
	var out []Violation
	byName := make(map[string][]*project.Module)
	for _, m := range c.Project.Modules {
		byName[m.Name] = append(byName[m.Name], m)
	}
	for _, m := range c.Project.Modules {
		if same := byName[m.Name]; len(same) > 1 {
			out = append(out, Violation{
				Module: m.Name, Path: modulePath(m),
				Message: fmt.Sprintf("duplicate module name %q (directories %s)", m.Name, dirs(same)),
			})
		}
	}

	g := graph.Modules(c.Project)
	for _, err := range g.Problems() {
		v := Violation{Message: err.Error()}
		var (
			unknown *graph.UnknownDependencyError
			cycle   *graph.CycleError
		)
		switch {
		case errors.As(err, &unknown):
			v.Module = unknown.Node
		case errors.As(err, &cycle):
			v.Module = cycle.Path[0]
		}
		if m := c.Project.Module(v.Module); m != nil {
			v.Path = modulePath(m)
		}
		out = append(out, v)
	}

	return out
}

func modulePath(m *project.Module) string {
	if m.Manifest != "" {
		return m.Manifest
	}

	return m.Dir
}

func dirs(ms []*project.Module) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Dir
	}

	return strings.Join(out, ", ")
}

// schemaLock: schema.lock of a module with schema files lists every object of its
// schema files and nothing else (docs/spec/MODULE_FORMAT.md, "schema.lock"): the order
// of an install comes from it.
type schemaLock struct{}

func (schemaLock) Name() string { return project.RuleSchemaLock }

const refreshHint = "run modhouse schema refresh"

func (schemaLock) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		lockPath := path.Join(m.Dir, project.LockFile)
		switch {
		case len(m.Schema) == 0 && !m.HasLock:
			continue
		case m.LockErr != nil:
			out = append(out, Violation{Module: m.Name, Path: lockPath, Message: m.LockErr.Error()})

			continue
		case m.Lock == nil:
			out = append(out, Violation{
				Module: m.Name, Path: modulePath(m),
				Message: "module has schema files but no schema.lock; " + refreshHint,
			})

			continue
		}
		files := make(map[string]bool)
		for _, f := range m.Schema {
			for _, obj := range objectNames(c, f) {
				files[obj.name] = true
				if _, ok := m.Lock.Objects[obj.name]; !ok {
					out = append(out, Violation{
						Module: m.Name, Path: f.Path, Line: obj.line,
						Message: fmt.Sprintf("object %s is not in schema.lock; %s", obj.name, refreshHint),
					})
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(m.Lock.Objects)) {
			if !files[name] {
				out = append(out, Violation{
					Module: m.Name, Path: lockPath,
					Message: fmt.Sprintf("schema.lock lists %s, which no schema file creates; %s", name, refreshHint),
				})
			}
		}
	}

	return out
}

// schemaLockCurrent: schema.lock of a module includes its newest migration (the
// migration it records, docs/spec/MODULE_FORMAT.md): a migration after it was not run
// by the schema refresh that wrote the lock, so its change is in no schema file.
// install does not refuse it: a bootstrap runs such a migration after the module is
// installed instead of recording it.
type schemaLockCurrent struct{}

func (schemaLockCurrent) Name() string { return "schema_lock_current" }

func (schemaLockCurrent) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		if m.Lock == nil || m.LockErr != nil {
			continue // schema_lock reports it
		}
		for _, mig := range m.Migrations {
			if mig.Valid && mig.Version > m.Lock.Migration {
				out = append(out, Violation{
					Module: m.Name, Path: mig.Path,
					Message: fmt.Sprintf("schema.lock includes the migrations up to %d, not this one: its change "+
						"is in no schema file; %s", m.Lock.Migration, refreshHint),
				})
			}
		}
	}

	return out
}
