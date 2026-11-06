package rules

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/graph"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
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

	g := Graph(c.Project)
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

// Graph returns the dependency graph of the project; for duplicate names the first
// module wins.
func Graph(p *project.Project) graph.Graph {
	g := make(graph.Graph, len(p.Modules))
	for _, m := range p.Modules {
		if _, ok := g[m.Name]; !ok {
			g[m.Name] = m.DependsOn
		}
	}

	return g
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

func (schemaLock) Name() string { return "schema_lock" }

const refreshHint = "run modhouse schema refresh"

func (schemaLock) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		lockPath := path.Join(m.Dir, "schema.lock")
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

// migrationNames: files directly in migrations/ are named YYYYMMDDHHMMSS_<description>.sql.
type migrationNames struct{}

func (migrationNames) Name() string { return "migration_names" }

func (migrationNames) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			if !mig.Valid {
				out = append(out, Violation{
					Module: m.Name, Path: mig.Path,
					Message: fmt.Sprintf("invalid migration name %q: expected YYYYMMDDHHMMSS_<description>.sql",
						mig.Name()),
				})
			}
		}
	}

	return out
}

// uniqueVersions: migration versions are unique across all modules.
type uniqueVersions struct{}

func (uniqueVersions) Name() string { return "unique_versions" }

func (uniqueVersions) Check(c *Context) []Violation {
	type owner struct {
		module string
		mig    *project.Migration
	}
	byVersion := make(map[int64][]owner)
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			if mig.Valid {
				byVersion[mig.Version] = append(byVersion[mig.Version], owner{m.Name, mig})
			}
		}
	}
	var out []Violation
	for v, owners := range byVersion {
		if len(owners) < 2 {
			continue
		}
		for _, o := range owners {
			var others []string
			for _, x := range owners {
				if x.mig != o.mig {
					others = append(others, x.mig.Path)
				}
			}
			out = append(out, Violation{
				Module: o.module, Path: o.mig.Path,
				Message: fmt.Sprintf("migration version %d is also used by %s", v, strings.Join(others, ", ")),
			})
		}
	}

	return out
}

// migrationOrder: migrations added since the base ref are newer than every migration
// of the same module at the base ref.
type migrationOrder struct{}

func (migrationOrder) Name() string { return "migration_order" }

func (migrationOrder) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			continue
		}
		var latest int64
		existing := make(map[int64]bool)
		for _, mig := range base.Migrations {
			if mig.Valid {
				existing[mig.Version] = true
				latest = max(latest, mig.Version)
			}
		}
		for _, mig := range m.Migrations {
			if !mig.Valid || existing[mig.Version] || mig.Version > latest {
				continue
			}
			out = append(out, Violation{
				Module: m.Name, Path: mig.Path,
				Message: fmt.Sprintf(
					"migration %d is older than %d, the latest migration of module %s at the base ref; "+
						"rename it with `modhouse migration rebase`", mig.Version, latest, m.Name),
			})
		}
	}

	return out
}

// fileObjectName: a schema file creates objects named after the file only.
type fileObjectName struct{}

func (fileObjectName) Name() string { return "file_object_name" }

func (fileObjectName) Check(c *Context) []Violation {
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		creates := c.Creates(sf.File)
		if len(creates) == 0 {
			out = append(out, Violation{
				Module: sf.Module.Name, Path: sf.File.Path,
				Message: "no CREATE TABLE | VIEW | MATERIALIZED VIEW | DICTIONARY statement found",
			})

			continue
		}
		for _, cr := range creates {
			v := Violation{Module: sf.Module.Name, Path: sf.File.Path, Line: cr.Line}
			switch {
			case cr.Database != "":
				v.Message = fmt.Sprintf("object name %s.%s must be unqualified", cr.Database, cr.Name)
			case cr.Name != sf.File.Stem():
				v.Message = fmt.Sprintf("creates %s, but the file name requires %s", cr.Name, sf.File.Stem())
			default:
				continue
			}
			out = append(out, v)
		}
	}

	return out
}

// modulePrefix: objects of a module with a prefix start with it.
type modulePrefix struct{}

func (modulePrefix) Name() string { return "module_prefix" }

func (modulePrefix) Check(c *Context) []Violation {
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		prefix := sf.Module.Prefix
		if prefix == "" {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			if !strings.HasPrefix(obj.name, prefix) {
				out = append(out, Violation{
					Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line,
					Message: fmt.Sprintf("object %s does not start with the module prefix %q", obj.name, prefix),
				})
			}
		}
	}

	return out
}

type object struct {
	name string
	line int
}

// objectNames returns the objects created by a schema file, or the file stem when the
// file has no recognized CREATE.
func objectNames(c *Context, f *project.File) []object {
	creates := c.Creates(f)
	if len(creates) == 0 {
		return []object{{name: f.Stem()}}
	}
	out := make([]object, len(creates))
	for i, cr := range creates {
		out[i] = object{name: cr.Name, line: cr.Line}
	}

	return out
}

// onCluster: in cluster topology every DDL statement of a schema file has ON CLUSTER.
type onCluster struct{}

func (onCluster) Name() string { return "on_cluster" }

func (onCluster) Check(c *Context) []Violation {
	if !c.Cluster {
		return nil
	}
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		for _, s := range c.Statements(sf.File) {
			if sqlfile.IsDDL(s) && !sqlfile.HasOnCluster(s) {
				out = append(out, Violation{
					Module: sf.Module.Name, Path: sf.File.Path, Line: s.Line,
					Message: s.Keyword(0) + " statement without ON CLUSTER",
				})
			}
		}
	}

	return out
}

// idempotentDDL: statements are safe to re-run.
type idempotentDDL struct{}

func (idempotentDDL) Name() string { return "idempotent_ddl" }

func (idempotentDDL) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				for _, p := range idempotencyProblems(s) {
					out = append(out, Violation{Module: m.Name, Path: f.Path, Line: p.line, Message: p.message})
				}
			}
		}
	}

	return out
}

type problem struct {
	message string
	line    int
}

func idempotencyProblems(s sqlfile.Statement) []problem {
	if cr, ok := sqlfile.ParseCreate(s); ok {
		if cr.Kind != sqlfile.View && !cr.IfNotExists && !cr.OrReplace {
			msg := fmt.Sprintf("CREATE %s %s without IF NOT EXISTS", kindWords(cr.Kind), cr.Name)

			return []problem{{message: msg, line: cr.Line}}
		}

		return nil
	}
	if d, ok := sqlfile.ParseDrop(s); ok {
		if !d.IfExists {
			return []problem{{message: fmt.Sprintf("DROP %s %s without IF EXISTS", d.Kind, d.Name), line: d.Line}}
		}

		return nil
	}
	a, ok := sqlfile.ParseAlter(s)
	if !ok {
		return nil
	}
	var out []problem
	for _, act := range a.Actions {
		if act.Guarded {
			continue
		}
		guard := "IF EXISTS"
		if act.Verb == "ADD" {
			guard = "IF NOT EXISTS"
		}
		out = append(out, problem{
			message: fmt.Sprintf("ALTER TABLE %s %s %s without %s", a.Name, act.Verb, act.Target, guard),
			line:    act.Line,
		})
	}

	return out
}

func kindWords(k sqlfile.ObjectKind) string {
	return strings.ToUpper(strings.ReplaceAll(string(k), "_", " "))
}

// noSet: no SET statement in any SQL file. Statements are sent one by one through a
// connection pool, so a session setting would reach an arbitrary later query instead
// of the following statements (ROADMAP, "Hardening follow-ups": SET in files).
type noSet struct{}

func (noSet) Name() string { return "no_set" }

func (noSet) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if sqlfile.IsSet(s) {
					out = append(out, Violation{
						Module: m.Name, Path: f.Path, Line: s.Line, Message: sqlfile.ErrSet.Error(),
					})
				}
			}
		}
	}

	return out
}

// variables: every ${NAME} is well-formed and defined.
type variables struct{}

func (variables) Name() string { return "variables" }

func (variables) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, p := range envsub.Scan(string(f.Content)) {
				v := Violation{Module: m.Name, Path: f.Path, Line: p.Line}
				switch {
				case !p.Valid:
					v.Message = fmt.Sprintf(
						"malformed placeholder %q: use ${NAME} with NAME matching ^[A-Z][A-Z0-9_]*$",
						placeholderText(p.Name))
				case !defined(c.Vars, p.Name):
					v.Message = fmt.Sprintf("variable ${%s} is not defined in vars", p.Name)
				default:
					continue
				}
				out = append(out, v)
			}
		}
	}

	return out
}

func placeholderText(name string) string {
	if strings.HasPrefix(name, "${") {
		return name
	}

	return "${" + name + "}"
}

func defined(vars envsub.Lookup, name string) bool {
	if vars == nil {
		return false
	}
	_, ok := vars(name)

	return ok
}

// uniqueObjectNames: an object name is declared by one module only.
type uniqueObjectNames struct{}

func (uniqueObjectNames) Name() string { return "unique_object_names" }

func (uniqueObjectNames) Check(c *Context) []Violation {
	type decl struct {
		module string
		path   string
		line   int
	}
	byName := make(map[string][]decl)
	for _, sf := range c.SchemaFiles() {
		for _, obj := range objectNames(c, sf.File) {
			byName[obj.name] = append(byName[obj.name], decl{sf.Module.Name, sf.File.Path, obj.line})
		}
	}
	var out []Violation
	for name, decls := range byName {
		modules := make([]string, 0, len(decls))
		for _, d := range decls {
			modules = append(modules, d.module)
		}
		slices.Sort(modules)
		modules = slices.Compact(modules)
		if len(modules) < 2 {
			continue
		}
		for _, d := range decls {
			out = append(out, Violation{
				Module: d.module, Path: d.path, Line: d.line,
				Message: fmt.Sprintf("object %s is declared by modules %s", name, strings.Join(modules, ", ")),
			})
		}
	}

	return out
}
