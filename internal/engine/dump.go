package engine

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// SchemaLock is the content of schema.lock (docs/spec/MODULE_FORMAT.md).
type SchemaLock = project.Lock

// Dump is the result of Engine.Dump: schema files and schema.lock of one module.
type Dump struct {
	Module string      `json:"module"`
	Files  []DumpFile  `json:"files"`
	Lock   *SchemaLock `json:"-"`
	// Portable is what a dump of a live database wrote as variables and found the
	// environment needs; nil for schema refresh.
	Portable *PortableDump `json:"portable,omitempty"`
	// Excluded are the objects of the database dump.exclude left out.
	Excluded []string `json:"excluded,omitempty"`
}

// DumpFile is one generated schema file.
type DumpFile struct {
	Path    string `json:"path"` // relative to the schema directory, e.g. "users.sql"
	Object  string `json:"object"`
	Kind    string `json:"kind"`
	Content []byte `json:"-"`
	// Verbatim is set when the object did not change and its file is kept as it is.
	Verbatim bool `json:"verbatim,omitempty"`
}

// Dump generates schema files and schema.lock of a module from the live database
// (docs/spec/CLI.md, "schema dump"). It takes the objects of the current database that no
// other module declares (and that start with the module prefix, if it has one),
// skipping state tables and .inner tables. An object keeps the schema file it has in the
// module (any folder); a new one goes to the root of schema/ (docs/DESIGN.md, "Naming and
// files"). A live database has no history, and a module with one is refused
// (checkDumpable): the files are the server's DDL by the built-in transforms, with the
// places that name the environment as variables (PortableDump) and the placeholders of
// the previous files kept. Nothing else may change the database meanwhile.
func (e *Engine) Dump(ctx context.Context, module string, opts ...RunOption) (*Dump, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	ro := newRunOptions(opts)
	if p.Module(module) == nil {
		return nil, &UnknownModuleError{Name: module}
	}
	if err := checkDumpable(p.Module(module), ro.previous); err != nil {
		return nil, err
	}
	// Without previous files where the dump writes, they are those of the module.
	if ro.previous != nil && len(ro.previous.schema) > 0 {
		p = ro.previous.into(p, module)
	}
	m := p.Module(module)
	if err := checkDumpPrefix(m); err != nil {
		return nil, err
	}
	f, err := e.dumpFacts(ctx, p, nil, ro.owners)
	if err != nil {
		return nil, err
	}
	keep := dumpObjects(m, f.tables, f.owners)
	excluded := excludeObjects(keep, e.opts.dump.Exclude)
	if e.opts.topology.IsCluster() {
		if err := e.checkDumpCatalog(ctx, m, f); err != nil {
			return nil, err
		}
	}
	d := newDump(m, f, 0)
	d.Excluded = excluded
	if d.Portable, err = e.newPortable(ctx, p, module, f.k); err != nil {
		return nil, err
	}
	err = e.dumpTables(ctx, m, f, keep, d, nil, func(o dumpedObject) (objectFile, error) {
		out, err := e.portableFile(ctx, d.Portable, f, o)
		if err != nil {
			return objectFile{}, fmt.Errorf("%s: %w", o.t.Name, err)
		}

		return out, nil
	})
	if err != nil {
		return nil, err
	}
	if err := checkOneFileEach(d.Files); err != nil {
		return nil, err
	}
	if err := checkExcludedRefs(d, e.opts.dump.Exclude); err != nil {
		return nil, err
	}
	d.Portable.keeper.observeOthers(p, f.graph, d.Lock.Objects)
	if err := d.Portable.refused(f.k.DB); err != nil {
		return nil, err
	}

	return d, nil
}

// portableFile is the file and the lock entry of the live object o.
func (e *Engine) portableFile(ctx context.Context, p *PortableDump, f *dumpFacts, o dumpedObject,
) (objectFile, error) {
	dumped, err := e.serverFile(ctx, f, o.t.Name, o.src, o.cluster, nil)
	if err != nil {
		return objectFile{}, err
	}
	live := liveObject{dumped: dumped, entry: ddl.LockDDL(o.canonical), canonical: o.canonical}
	if live, err = p.withDatabase(ctx, f, o, live); err != nil {
		return objectFile{}, err
	}
	content, entry, err := p.write(ctx, o.t, o.sf, live)

	return objectFile{content: content, entry: entry}, err
}

// checkDumpCatalog guards live dumps against silently dropping objects that
// exist only on other replicas. It checks names, not DDL equivalence or placement.
func (e *Engine) checkDumpCatalog(ctx context.Context, m *Module, f *dumpFacts) error {
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return err
	}
	// Unlike installation in replicated topology, a dump needs the whole catalog.
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"skip_unavailable_shards": 0}))
	placement, err := ddl.ReplicaPlacement(ctx, e.db, srv.Cluster, srv.Database)
	if err != nil {
		return err
	}
	var remote []ddl.Table
	for name := range placement.Hosts {
		if f.graph.Objects[name] == nil {
			remote = append(remote, ddl.Table{Name: name})
		}
	}
	keep := dumpObjects(m, remote, f.owners)
	excludeObjects(keep, e.opts.dump.Exclude)
	var missing []string
	for name, selected := range keep {
		if selected {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return refuseDump("objects only on other replicas: %s; "+
			"connect to a replica with the complete selected catalog or narrow the dump scope",
			strings.Join(missing, ", "))
	}

	return nil
}

// dumpFacts are what a dump reads of the database, once for all the modules of schema
// refresh.
type dumpFacts struct {
	tables []ddl.Table
	k      *ddl.Canonicalizer // its DB is the current database
	// version is the version of the server and graph the object graph (schema.lock).
	version string
	graph   *ddl.Graph
	// Effective ownership and classes are shared by every module of this dump.
	owners  map[string]string
	classes map[string]ddl.ClassOf
	// defaults are default_replica_path and default_replica_name of the server
	// (serverReplicaDefaults).
	defaults server.ReplicaDefault
	// Canonical DDL is derived from the graph on demand. A dump needs only the objects
	// of its module; refresh proof also needs their dependencies.
	canonical map[string]string
}

// canonicalDDL returns the canonical form of an object in this fixed catalog.
func (f *dumpFacts) canonicalDDL(ctx context.Context, name string) (string, error) {
	if c, ok := f.canonical[name]; ok {
		return c, nil
	}
	c, err := f.k.Canonical(ctx, f.graph.Objects[name].Create)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	f.canonical[name] = c
	return c, nil
}

// canonicalSchema completes the snapshot for proof, including objects of
// dependencies that were not selected for regeneration.
func (f *dumpFacts) canonicalSchema(ctx context.Context) (map[string]string, error) {
	for _, t := range f.tables {
		if !DefaultStateTables().Has(t.Name) {
			if _, err := f.canonicalDDL(ctx, t.Name); err != nil {
				return nil, err
			}
		}
	}
	return f.canonical, nil
}

// dumpFacts reuses the graph proved by refresh. A standalone dump reads its own.
func (e *Engine) dumpFacts(ctx context.Context, p *Project, g *ddl.Graph,
	recorded map[string]string,
) (*dumpFacts, error) {
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	f := &dumpFacts{canonical: make(map[string]string)}
	var err error
	if f.version, err = ddl.Version(ctx, e.db); err != nil {
		return nil, err
	}
	if g == nil {
		g, err = ddl.ReadGraph(ctx, e.db)
		if err != nil {
			return nil, err
		}
	}
	f.graph = g
	f.owners = e.dumpOwners(p, recorded)
	f.classes = g.Classes(e.classesWith(p, g))
	f.tables = g.Tables()
	f.k = ddl.CanonicalizerForTables(e.db, g.Database, f.tables)
	if err := ddl.MarkAggregates(ctx, e.db, f.graph); err != nil {
		return nil, err
	}
	if f.defaults, err = e.serverReplicaDefaults(ctx); err != nil {
		return nil, err
	}

	return f, nil
}

// newDump is an empty dump of module m at the migration boundary.
func newDump(m *Module, f *dumpFacts, boundary int64) *Dump {
	return &Dump{
		Module: m.Name,
		Lock: &SchemaLock{
			Version: project.LockVersion, ServerVersion: f.version, Migration: boundary,
			Objects: map[string]project.LockObject{},
		},
	}
}

// dumpedObject is what dumpTables knows of an object before its file is written: sf is
// the module's file of it, nil for a new one.
type dumpedObject struct {
	t                       ddl.Table
	sf                      *File
	src, canonical, cluster string
}

// objectFile is the file of an object and its lock DDL; verbatim keeps the old entry,
// skip leaves the object out (problems reported later).
type objectFile struct {
	content, entry string
	verbatim, skip bool
	old            project.LockObject
}

// dumpTables dumps the tables to keep of the current database into d: the files (at the
// path of the module's file of the object, file writes the content) and the lock
// entries with their class and references from the graph of f. pv, the history of schema
// refresh, moves a renamed object next to its old file.
func (e *Engine) dumpTables(ctx context.Context, m *Module, f *dumpFacts, keep map[string]bool, d *Dump,
	pv *provenance, file func(dumpedObject) (objectFile, error),
) error {
	g, facts := f.graph, f
	files := schemaObjects(m)
	for _, t := range f.tables {
		if !keep[t.Name] {
			continue
		}
		if why := project.NotFileName(t.Name); why != "" {
			return fmt.Errorf("%w: %q: %s", ErrNotFileName, t.Name, why)
		}
		src := g.Objects[t.Name].Create
		canonical, err := facts.canonicalDDL(ctx, t.Name)
		if err != nil {
			return err
		}
		f := DumpFile{Object: t.Name, Kind: ddl.KindOf(t.Engine, src)}
		lo := project.LockObject{
			Kind: f.Kind, Class: string(facts.classes[t.Name].Class), After: lockAfter(g.Objects[t.Name]),
		}
		if o := g.Objects[t.Name]; o != nil {
			lo.Unconfirmed, lo.TableFunctions = o.Unconfirmed(), o.TableFunctions
			lo.Aggregates, lo.PicksRows = o.Aggregates, o.PicksRows
		}
		sf := files[t.Name]
		f.Path = t.Name + ".sql"
		if sf != nil {
			f.Path = m.SchemaPath(sf)
		} else if old := pv.renamedFrom(files, t.Name); old != nil {
			// A renamed object moves to a file of its new name in the folder of its old one.
			f.Path = path.Join(path.Dir(m.SchemaPath(old)), f.Path)
		}
		lo.File = f.Path
		cluster := e.dumpCluster(m, t.Name, f.Kind, t.Engine)
		out, err := file(dumpedObject{t: t, sf: sf, src: src, canonical: canonical, cluster: cluster})
		switch {
		case err != nil:
			return err
		case out.skip:
			continue
		case out.verbatim:
			f.Content, f.Verbatim, lo.DDL = sf.Content, true, out.old.DDL
			keepConfirmed(&lo, out.old)
		default:
			f.Content, lo.DDL = []byte(out.content), out.entry
		}
		d.Files = append(d.Files, f)
		d.Lock.Objects[t.Name] = lo
	}
	slices.SortFunc(d.Files, func(a, b DumpFile) int { return strings.Compare(a.Path, b.Path) })

	return nil
}

// serverReplicaDefaults are default_replica_path and default_replica_name of the
// connected server (one host), read only for dump.replicated_args "omit".
func (e *Engine) serverReplicaDefaults(ctx context.Context) (server.ReplicaDefault, error) {
	if e.opts.dump.ReplicatedArgs != ddl.OmitReplicatedArgs {
		return server.ReplicaDefault{}, nil
	}
	hosts, err := server.ReplicaDefaults(ctx, e.db, "")
	for _, d := range hosts {
		return d, err
	}

	return server.ReplicaDefault{}, err
}

// dumpCluster is the cluster a dumped CREATE of the object of module m gets ON CLUSTER
// for: "" on a single node, in a Replicated database and for objects allowed on_cluster
// (a refreshable view, allow in objects of module.yaml).
func (e *Engine) dumpCluster(m *Module, name, kind, engine string) string {
	if c := e.opts.topology.OnCluster(); c != "" &&
		!project.EffectOf(m, name, kind, engine, "", e.opts.topology.Replicated).Allows(project.RuleOnCluster) {
		return c
	}

	return ""
}

// serverFile is the common server-to-file path for live, portable and history
// dumps. A verbatim definition never enters it.
func (e *Engine) serverFile(ctx context.Context, facts *dumpFacts,
	name, raw, cluster string, origin *sqlfile.Origin,
) (string, error) {
	formatted, err := ddl.Format(ctx, e.db, raw)
	if err != nil {
		return "", fmt.Errorf("format %s: %w", name, err)
	}
	dc := e.opts.dump
	return ddl.Transform(formatted, ddl.TransformOptions{
		DB: facts.k.DB, Scratch: facts.k.Scratch, Objects: facts.k.Objects, Name: name, OnCluster: cluster,
		ReplicatedArgs: dc.ReplicatedArgs, DatabaseVar: dc.DatabaseVar,
		DefaultReplicaPath: facts.defaults.Path, DefaultReplicaName: facts.defaults.Name,
		Defined: defined(origin),
	}), nil
}

// unchanged returns the schema.lock entry of an object when no migration of the history
// touched it (provenance.touched) and its canonical DDL, its placeholders expanded with
// the values of this run and formatted by this server, equals live: the object did not
// change and keeps its file (sf) verbatim. Equal DDL alone does not tell: equal values
// hide ${M} written where ${N} was, the server hides a password and the arguments of
// the calls of parameterised views.
func (e *Engine) unchanged(ctx context.Context, k *ddl.Canonicalizer, pv *provenance, m *Module, sf *File,
	name, live string,
) (project.LockObject, bool) {
	if sf == nil || m.Lock == nil || pv.touched(name) {
		return project.LockObject{}, false
	}
	old, ok := m.Lock.Objects[name]
	if !ok {
		return project.LockObject{}, false
	}
	// Values in one environment cannot distinguish stale lock bindings from
	// current ones. Derive the expected bindings, including canonical masking.
	if !pv.lockBindingsMatch(name, live, old.DDL) {
		return project.LockObject{}, false
	}
	// An entry this run cannot compare (a variable it does not define, a text this
	// server does not format) counts as changed: the object is then taken from the
	// history, which proves its own result.
	want, err := e.lockDDL(ctx, k, old.DDL) // its error hides the values of the variables
	if err != nil {
		e.opts.logger.DebugContext(ctx, "schema.lock entry not compared", "object", name, "error", err)

		return project.LockObject{}, false
	}
	same, err := k.Same(ctx, want, live)
	if err != nil {
		e.opts.logger.DebugContext(ctx, "schema.lock entry not compared", "object", name, "error",
			e.redact.Wrap(err))

		return project.LockObject{}, false
	}

	return old, same
}

// dumpOwners resolves the ownership once: declarations win over the objects
// observed during migrations. Keep the installer's first declaration on conflict.
func (e *Engine) dumpOwners(p *Project, recorded map[string]string) map[string]string {
	owners := make(map[string]string, len(recorded))
	for _, mod := range p.Modules {
		for _, f := range mod.Schema {
			if c, _, ok := e.firstCreate(f); ok && owners[c.Name] == "" {
				owners[c.Name] = mod.Name
			}
		}
	}
	for name, module := range recorded {
		if owners[name] == "" {
			owners[name] = module
		}
	}
	return owners
}

// dumpObjects selects the objects of the module from the resolved ownership.
func dumpObjects(m *Module, tables []ddl.Table, owners map[string]string) map[string]bool {
	keep := make(map[string]bool)
	for _, t := range tables {
		switch {
		case owners[t.Name] != "" && owners[t.Name] != m.Name, DefaultStateTables().Has(t.Name):
		case m.Prefix != "" && !strings.HasPrefix(t.Name, m.Prefix):
		default:
			keep[t.Name] = true
		}
	}

	return keep
}

// checkDumpable refuses the dump of a module that has a history of its own: migration
// files, also invalid ones, or a schema.lock that includes migrations, in the module m or
// where the dump writes (previous, --out). A dump knows no history; its lock claims none,
// and over such a module a fresh install would run again what the schema has. A
// schema.lock of m that cannot be read may include migrations.
func checkDumpable(m *Module, previous *previousFiles) error {
	if m.LockErr != nil {
		return fmt.Errorf("module %s: the migrations its schema.lock includes are unknown, a dump does not replace it "+
			"(schema refresh writes it; delete it if the module never had migrations): %w", m.Name, m.LockErr)
	}
	var reason string
	switch {
	case len(m.Migrations) > 0:
		reason = "has migrations"
	case m.Lock != nil && m.Lock.Migration != 0:
		reason = fmt.Sprintf("has a schema.lock that includes migrations up to %d", m.Lock.Migration)
	case previous != nil && previous.lock != nil && previous.lock.Migration != 0:
		reason = fmt.Sprintf("would replace a schema.lock that includes migrations up to %d", previous.lock.Migration)
	case previous != nil && previous.migrations:
		reason = "would be written next to migrations"
	default:
		return nil
	}

	return refuseDump("module %s %s: its schema comes from them, write it with schema refresh (schema dump exports a "+
		"database into a module without migrations; diff compares two databases)", m.Name, reason)
}

// checkOneFileEach refuses two objects of one file: the second would overwrite the first.
// A new object goes to a file of its name, which may be that of another object (rule
// file_object_name). Paths that differ only in case are one file where the file system
// says so (docs/spec/MODULE_FORMAT.md).
func checkOneFileEach(files []DumpFile) error {
	seen := make(map[string]DumpFile, len(files))
	for _, f := range files {
		key := strings.ToLower(f.Path)
		if other, ok := seen[key]; ok {
			return refuseDump("two objects would be written into %s: %s and %s; rename the file to the name of the "+
				"object it declares, or move it to another folder",
				f.Path, min(other.Object, f.Object), max(other.Object, f.Object))
		}
		seen[key] = f
	}

	return nil
}

// checkDumpPrefix refuses a schema file of m that declares an object without the prefix
// of the module: no module would dump the object, and the dump would remove its file.
func checkDumpPrefix(m *Module) error {
	if m.Prefix == "" {
		return nil
	}
	var foreign []string
	for name, f := range schemaObjects(m) {
		if !strings.HasPrefix(name, m.Prefix) {
			foreign = append(foreign, name+" ("+f.Path+")")
		}
	}
	if len(foreign) == 0 {
		return nil
	}
	slices.Sort(foreign)

	return refuseDump("module %s has the prefix %s, and its schema files declare objects without it: %s; move them to "+
		"another module, or change the prefix", m.Name, m.Prefix, strings.Join(foreign, ", "))
}

// keepConfirmed keeps in the entry of an unchanged object what the server that wrote its
// old entry confirmed: the same canonical DDL, told by a server that could tell (the
// target of a view is in system.tables only from ClickHouse 26.8), so that a refresh on
// an older server does not lose it. A reference stays unconfirmed only when neither
// server confirmed it; the table functions are kept when this server logged none.
func keepConfirmed(lo *project.LockObject, old project.LockObject) {
	lo.Unconfirmed = slices.DeleteFunc(lo.Unconfirmed, func(to string) bool {
		_, was := old.After[to]

		return was && old.Confirmed(to)
	})
	if len(lo.Unconfirmed) == 0 {
		lo.Unconfirmed = nil
	}
	if len(lo.TableFunctions) == 0 {
		lo.TableFunctions = old.TableFunctions
	}
}

// into returns p with the files of module replaced by pf.
func (pf *previousFiles) into(p *Project, module string) *Project {
	out := *p
	out.Modules = slices.Clone(p.Modules)
	for i, m := range out.Modules {
		if m.Name != module {
			continue
		}
		c := *m
		c.Schema, c.Lock, c.HasLock, c.LockErr = nil, pf.lock, pf.lock != nil, nil
		for _, f := range pf.schema {
			p := path.Join(m.Dir, project.SchemaDir, f.Path)
			c.Schema = append(c.Schema, &project.File{Path: p, Content: f.Content})
		}
		out.Modules[i] = &c
	}

	return &out
}

// excludeObjects drops from keep the objects that match a pattern of dump.exclude and
// returns them.
func excludeObjects(keep map[string]bool, patterns []string) []string {
	var out []string
	for name, ok := range keep {
		if ok && excluded(name, patterns) {
			keep[name] = false
			out = append(out, name)
		}
	}
	slices.Sort(out)

	return out
}

// checkExcludedRefs refuses a dump whose objects reference an excluded one: installed
// without it, they would fail or read nothing.
func checkExcludedRefs(d *Dump, patterns []string) error {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(d.Lock.Objects)) {
		for _, to := range slices.Sorted(maps.Keys(d.Lock.Objects[name].After)) {
			if excluded(to, patterns) {
				out = append(out, name+" → "+to)
			}
		}
	}
	if len(out) > 0 {
		return refuseDump("these objects reference an object dump.exclude leaves out, and could not be installed "+
			"without it: %s; exclude them too, or keep it", strings.Join(out, ", "))
	}

	return nil
}
