package rules

import (
	"bytes"
	"cmp"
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
				Message: fmt.Sprintf("no CREATE statement found: a schema file creates the object of its name (%s)",
					sf.File.Stem()),
			})

			continue
		}
		for _, cr := range creates {
			v := Violation{Module: sf.Module.Name, Path: sf.File.Path, Line: cr.Line}
			switch {
			case cr.Database != "":
				v.Message = fmt.Sprintf("object name %s.%s must be unqualified", cr.Database, cr.Name)
			case project.NotFileName(cr.Name) != "":
				why := project.NotFileName(cr.Name)
				v.Message = fmt.Sprintf("object name %q cannot be a file name: %s", cr.Name, why)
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

// onCluster: in cluster topology every statement of a schema file whose verb accepts
// ON CLUSTER has it.
type onCluster struct{}

func (onCluster) Name() string { return "on_cluster" }

func (onCluster) Check(c *Context) []Violation {
	if !c.Cluster {
		return nil
	}
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		for _, s := range c.Statements(sf.File) {
			if sqlfile.AcceptsOnCluster(s) && !sqlfile.HasOnCluster(s) {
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
				for _, p := range idempotencyProblems(s, f.Stem()) {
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

func idempotencyProblems(s sqlfile.Statement, stem string) []problem {
	if cr, ok := sqlfile.ParseCreateOf(s, stem); ok {
		if cr.Kind != sqlfile.View && !cr.IfNotExists && !cr.OrReplace {
			msg := fmt.Sprintf("CREATE %s %s without IF NOT EXISTS", kindWords(cr), cr.Name)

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

func kindWords(cr sqlfile.Create) string {
	if cr.Words != "" {
		return cr.Words
	}

	return strings.ToUpper(strings.ReplaceAll(string(cr.Kind), "_", " "))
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

// hiddenPassword: no '[HIDDEN]' in a string literal of a CREATE. The server never
// shows a password or another secret (a Kafka SASL password, credentials in a URL, s3
// keys, …: which ones depends on the release); a dump writes what it shows and lists the
// line (docs/DESIGN.md, "Schema refresh"): the author writes the placeholder there.
type hiddenPassword struct{}

func (hiddenPassword) Name() string { return "hidden_password" }

func (hiddenPassword) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			for _, s := range c.Statements(f) {
				if _, ok := sqlfile.ParseCreate(s); !ok {
					continue
				}
				for _, t := range s.Tokens {
					if t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'") &&
						strings.Contains(sqlfile.Unquote(t.Text), "[HIDDEN]") {
						out = append(out, Violation{
							Module: m.Name, Path: f.Path, Line: t.Line,
							Message: "'[HIDDEN]' is what the server shows instead of a secret, not the secret: " +
								"write its placeholder (e.g. PASSWORD '${CLICKHOUSE_PASSWORD}')",
						})
					}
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

// uniqueObjectNames: an object name is declared once in the project (docs/DESIGN.md,
// "Naming and files"): not by two modules, not by two files of a module, not in a
// spelling that differs only in case (case-insensitive file systems), not as a state
// table of modhouse.
type uniqueObjectNames struct{}

func (uniqueObjectNames) Name() string { return "unique_object_names" }

type decl struct {
	module string
	path   string
	name   string
	line   int
}

func (uniqueObjectNames) Check(c *Context) []Violation {
	byFold := make(map[string][]decl)
	for _, sf := range c.SchemaFiles() {
		for _, obj := range objectNames(c, sf.File) {
			key := strings.ToLower(obj.name)
			byFold[key] = append(byFold[key], decl{sf.Module.Name, sf.File.Path, obj.name, obj.line})
		}
	}
	state := make(map[string]string, len(c.StateTables))
	for _, t := range c.StateTables {
		state[strings.ToLower(t)] = t
	}
	var out []Violation
	for key, decls := range byFold {
		for _, d := range decls {
			v := Violation{Module: d.module, Path: d.path, Line: d.line}
			if t, ok := state[key]; ok {
				v.Message = fmt.Sprintf("object %s is named like the modhouse state table %s", d.name, t)
				out = append(out, v)
			}
			if msg := collision(d, decls); msg != "" {
				v.Message = msg
				out = append(out, v)
			}
		}
	}

	return out
}

// collision says how the other declarations of a name in any case collide with d.
func collision(d decl, decls []decl) string {
	var modules, paths, spellings []string
	for _, o := range decls {
		if o.name != d.name {
			spellings = append(spellings, o.name)

			continue
		}
		modules = append(modules, o.module)
		paths = append(paths, o.path)
	}
	slices.Sort(modules)
	modules = slices.Compact(modules)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	slices.Sort(spellings)
	spellings = slices.Compact(spellings)
	switch {
	case len(modules) > 1:
		return fmt.Sprintf("object %s is declared by modules %s", d.name, strings.Join(modules, ", "))
	case len(paths) > 1:
		return fmt.Sprintf("object %s is declared by files %s", d.name, strings.Join(paths, ", "))
	case len(spellings) > 0:
		return fmt.Sprintf("object %s differs only in case from %s", d.name, strings.Join(spellings, ", "))
	default:
		return ""
	}
}

// naming: object names follow the pattern configured for their kind (naming in
// modhouse.yaml), after the module prefix. Without configured patterns it checks nothing.
type naming struct{}

func (naming) Name() string { return "naming" }

func (naming) Check(c *Context) []Violation {
	if len(c.Naming) == 0 {
		return nil
	}
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		kind, _ := c.Kind(sf)
		pattern, ok := c.Naming[kind]
		if !ok {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			name := strings.TrimPrefix(obj.name, sf.Module.Prefix)
			if ok, _ := path.Match(pattern, name); ok {
				continue
			}
			msg := fmt.Sprintf("%s %s does not match the naming pattern %q", kind, obj.name, pattern)
			if sf.Module.Prefix != "" {
				msg += fmt.Sprintf(" after the module prefix %q", sf.Module.Prefix)
			}
			out = append(out, Violation{Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line, Message: msg})
		}
	}

	return out
}

// alterOfTemplatedObject: an object the new migrations change, with a placeholder in its
// history, is defined by one statement that schema refresh can write as its file: a full
// CREATE, renamed at most (docs/DESIGN.md, "Schema refresh"). The history is the schema
// of the base ref and the migrations and repeatables added since, per module.
type alterOfTemplatedObject struct{}

func (alterOfTemplatedObject) Name() string { return "alter_of_templated_object" }

func (alterOfTemplatedObject) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	isVar := func(ph envsub.Placeholder) bool { return ph.Name != c.DatabaseVar }
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			continue
		}
		scripts, before := refreshScripts(base, m)
		h := sqlfile.History(scripts)
		for _, name := range slices.Sorted(maps.Keys(h)) {
			o := h[name]
			if o.Verbatim() || (o.Definition.Script < before && !slices.ContainsFunc(o.Changes,
				func(l sqlfile.Located) bool { return l.Script >= before })) {
				continue
			}
			l, ok := o.Templated(scripts, isVar)
			if !ok {
				continue
			}
			why := "is created by CREATE … AS"
			if len(o.Altered) > 0 {
				a := o.Altered[0]
				why = fmt.Sprintf("is changed by ALTER at %s:%d after its definition", scripts[a.Script].Path, a.Line)
			}
			out = append(out, Violation{
				Module: m.Name, Path: scripts[l.Script].Path, Line: l.Line,
				Message: fmt.Sprintf("%s has a placeholder in its history and %s: schema refresh cannot write "+
					"its file; redefine it with a full CREATE in a migration", name, why),
			})
		}
	}

	return out
}

// refreshScripts are the scripts a schema refresh of module m from base runs: the
// schema files of base (the first before), the migrations added since by version, the
// repeatables added or changed.
func refreshScripts(base, m *project.Module) ([]sqlfile.Script, int) {
	var scripts []sqlfile.Script
	for _, f := range base.Schema {
		scripts = append(scripts, sqlfile.Script{Module: m.Name, Path: f.Path, Raw: string(f.Content), Schema: true})
	}
	before := len(scripts)
	applied := make(map[int64]bool)
	for _, mig := range base.Migrations {
		applied[mig.Version] = true
	}
	migs := slices.Clone(m.Migrations)
	slices.SortFunc(migs, func(a, b *project.Migration) int { return cmp.Compare(a.Version, b.Version) })
	for _, mig := range migs {
		if !applied[mig.Version] {
			scripts = append(scripts, sqlfile.Script{Module: m.Name, Path: mig.Path, Raw: string(mig.Content)})
		}
	}
	for _, f := range m.Repeatables {
		if old := baseFile(base.Repeatables, f.Name()); old == nil || !bytes.Equal(old.Content, f.Content) {
			scripts = append(scripts, sqlfile.Script{Module: m.Name, Path: f.Path, Raw: string(f.Content)})
		}
	}

	return scripts, before
}

func baseFile(files []*project.File, name string) *project.File {
	for _, f := range files {
		if f.Name() == name {
			return f
		}
	}

	return nil
}

// oneViewPerStream: a lazy streaming source (Kafka, FileLog, …: Context.Streaming) is
// read by at most one materialized view (docs/DESIGN.md, "Order"). The source starts
// reading when its views are ready, and it is ready with the first one: on an install
// with messages waiting, the views created after it miss what it has read, and a view
// dropped and re-created by a migration misses what the others consume meanwhile. The
// views of a source are those whose schema.lock entry has it as fires_on.
type oneViewPerStream struct{}

func (oneViewPerStream) Name() string { return "one_view_per_stream" }

// refFiresOn is the kind of reference of a view to the table it fires on in schema.lock.
const refFiresOn = "fires_on"

func (oneViewPerStream) Check(c *Context) []Violation {
	if c.Streaming == nil {
		return nil
	}
	type source struct {
		sf     SchemaFile
		line   int
		engine string
	}
	sources := make(map[string]source)
	for _, sf := range c.SchemaFiles() {
		kind, engine := c.Kind(sf)
		if kind != project.KindTable || !c.Streaming(engine) {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			sources[obj.name] = source{sf: sf, line: obj.line, engine: engine}
		}
	}
	views := firedViews(c.Project)
	var out []Violation
	for _, name := range slices.Sorted(maps.Keys(views)) {
		vs := views[name]
		s, ok := sources[name]
		if !ok || len(vs) < 2 {
			continue
		}
		out = append(out, Violation{
			Module: s.sf.Module.Name, Path: s.sf.File.Path, Line: s.line,
			Message: fmt.Sprintf("%s (engine %s) is read by %d materialized views (%s): a streaming source "+
				"starts reading as soon as one of its views is ready, so on an install with messages waiting "+
				"the views created after the first one miss them, and a view dropped and re-created by a "+
				"migration misses what the others consume meanwhile; read %s with one materialized view "+
				"into a table and attach the others to that table", name, s.engine, len(vs),
				strings.Join(vs, ", "), name),
		})
	}

	return out
}

// firedViews maps every table that materialized views fire on to those views, sorted, by
// the fires_on edges of the schema.lock files of the projects.
func firedViews(ps ...*project.Project) map[string][]string {
	out := make(map[string][]string)
	for _, p := range ps {
		for _, m := range p.Modules {
			if m.Lock == nil {
				continue
			}
			for name, o := range m.Lock.Objects {
				for to, ref := range o.After {
					if ref == refFiresOn && !slices.Contains(out[to], name) {
						out[to] = append(out[to], name)
					}
				}
			}
		}
	}
	for to := range out {
		slices.Sort(out[to])
	}

	return out
}

// renameOfViewSource: the migrations and repeatables added since the base ref do not
// RENAME a table that materialized views fire on (by schema.lock at the base ref or
// now). Up to ClickHouse 26.3 the views stay with the name and fire on the next table
// that takes it; on 26.10 their edge moves to the renamed table while their query still
// names the old one, and neither table fires them (docs/research/SERVER_FACTS.md,
// addendum 2026-11-10). EXCHANGE TABLES and CREATE OR REPLACE TABLE keep the views at
// the name on every release.
type renameOfViewSource struct{}

func (renameOfViewSource) Name() string { return "rename_of_view_source" }

func (renameOfViewSource) Check(c *Context) []Violation {
	if c.Base == nil {
		return nil
	}
	views := firedViews(c.Base, c.Project)
	var out []Violation
	for _, m := range c.Project.Modules {
		base := c.Base.Module(m.Name)
		if base == nil {
			base = &project.Module{Name: m.Name}
		}
		scripts, before := refreshScripts(base, m)
		for _, sc := range scripts[before:] {
			for _, st := range sqlfile.Statements(sc.Raw) {
				for _, p := range sqlfile.RenamedTables(st) {
					vs := views[p[0]]
					if len(vs) == 0 {
						continue
					}
					out = append(out, Violation{
						Module: m.Name, Path: sc.Path, Line: st.Line,
						Message: fmt.Sprintf("RENAME of %s, which materialized views fire on (%s): up to ClickHouse "+
							"26.3 they stay with the name %s and fire on the next table that takes it, on 26.10 they "+
							"fire on neither table, and the inserts are lost with no error; swap the tables with "+
							"EXCHANGE TABLES, or redefine %s with CREATE OR REPLACE TABLE, which keep the views at "+
							"the name", p[0], strings.Join(vs, ", "), p[0], p[0]),
					})
				}
			}
		}
	}

	return out
}
