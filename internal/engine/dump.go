package engine

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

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
	// Partial is set when Objects limited the dump; Write then keeps other files.
	Partial bool `json:"partial"`
	// InitialData are the files with the rows of the tables module.yaml declares.
	InitialData []DataFile `json:"initial_data,omitempty"`
	// Portable is what a dump wrote as variables and found the environment needs; nil for
	// schema refresh, whose variables are those of the history.
	Portable *PortableDump `json:"portable,omitempty"`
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

// DataFile is the generated file with the rows of a table.
type DataFile struct {
	DataTable

	Content []byte `json:"-"`
}

// Dump generates schema files and schema.lock of a module from the live database
// (docs/spec/CLI.md, "schema dump"). It takes the objects of the current database that no
// other module declares (and that start with the module prefix, if it has one),
// skipping state tables and .inner tables; Objects narrows them further. An object
// keeps the schema file it has in the module (any folder); a new one goes to the root
// of schema/ (docs/DESIGN.md, "Naming and files"). A live database has no history: the
// files are the server's DDL by the built-in transforms, with the places that name the
// environment as variables (PortableDump) and the placeholders of the previous files kept.
// Nothing else may change the database meanwhile: the catalog and the journal are read
// one after the other.
func (e *Engine) Dump(ctx context.Context, module string, opts ...RunOption) (*Dump, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	ro := newRunOptions(opts)
	f, err := e.dumpFacts(ctx, p, nil, ro.owners)
	if err != nil {
		return nil, err
	}

	return e.dump(ctx, p, f, module, ro, nil)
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
	// Canonical DDL is derived from the graph on demand. Partial dumps only
	// need selected objects; refresh proof also needs their dependencies.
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

// dump is Dump of the project p with the facts f; with the history of schema refresh
// (pv) the objects come from it.
func (e *Engine) dump(ctx context.Context, p *Project, f *dumpFacts, module string, ro runOptions,
	pv *provenance,
) (*Dump, error) {
	m := p.Module(module)
	if m == nil {
		return nil, &UnknownModuleError{Name: module}
	}
	keep, err := dumpObjects(m, f.tables, f.owners, ro.objects)
	if err != nil {
		return nil, err
	}
	boundary := m.LastMigration() // the history of schema refresh ran them all
	if pv == nil {
		if boundary, err = e.catalogDump(ctx, m, keep, len(ro.objects) > 0); err != nil {
			return nil, err
		}
	}
	d := &Dump{
		Module: module, Partial: len(ro.objects) > 0,
		Lock: &SchemaLock{
			Version: project.LockVersion, ServerVersion: f.version, Migration: boundary,
			Objects: map[string]project.LockObject{},
		},
	}
	if pv == nil {
		kp, err := e.newKeeper(ctx, f.k)
		if err != nil {
			return nil, err
		}
		d.Portable = &PortableDump{used: map[string]bool{}, dbVar: e.opts.dump.DatabaseVar, keeper: kp}
		reserveNames(p, d.Portable.used)
	}

	if err := e.dumpTables(ctx, m, f, keep, d, pv); err != nil {
		return nil, err
	}
	if pv == nil {
		if err := e.dumpData(ctx, p, f, keep, d); err != nil {
			return nil, err
		}
		if err := checkExcludedRefs(d, e.opts.dump.Exclude); err != nil {
			return nil, err
		}
		d.Portable.keeper.observeOthers(p, f.graph, d.Lock.Objects)
		if err := d.Portable.refused(f.k.DB); err != nil {
			return nil, err
		}
	}

	return d, nil
}

// catalogDump leaves the excluded objects (dump.exclude) out of keep and returns the
// boundary of the lock of a dump that reads the catalog of the server alone. A module with
// migrations excludes nothing: an install would record the one that creates the object.
func (e *Engine) catalogDump(ctx context.Context, m *Module, keep map[string]bool, partial bool) (int64, error) {
	excluded, err := excludeObjects(keep, e.opts.dump.Exclude)
	if err != nil {
		return 0, err
	}
	if len(excluded) > 0 && m.LastMigration() > 0 {
		return 0, unprovenBoundary(m, "dump.exclude leaves out "+strings.Join(excluded, ", ")+
			", which one of them may have created")
	}

	return e.dumpBoundary(ctx, m, partial)
}

// dumpTables dumps the tables to keep of the current database into d: the files (at the
// path of the module's file of the object) and the lock entries with their class and
// references from the graph of f. With the history of schema refresh (pv) an unchanged
// object keeps its file and entry verbatim and a changed one comes from its definition
// (fromHistory).
func (e *Engine) dumpTables(ctx context.Context, m *Module, f *dumpFacts, keep map[string]bool, d *Dump,
	pv *provenance,
) error {
	k, g, facts := f.k, f.graph, f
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
		var (
			old project.LockObject
			ok  bool
		)
		if pv != nil {
			old, ok = e.unchanged(ctx, k, pv, m, sf, t.Name, canonical)
		}
		switch {
		case ok:
			f.Content, f.Verbatim, lo.DDL = sf.Content, true, old.DDL
			keepConfirmed(&lo, old)
		case pv != nil:
			content, entry, err := e.historyFile(ctx, pv, facts, m.Name, t.Name, src, canonical, cluster)
			if err != nil {
				return err
			}
			if content == "" {
				continue // refresh reports the collected provenance problems before proof
			}
			f.Content, lo.DDL = []byte(content), entry
		default:
			content, entry, err := e.liveDumpFile(ctx, facts, d, t, sf, src, canonical, cluster)
			if err != nil {
				return err
			}
			f.Content, lo.DDL = []byte(content), entry
		}
		if pv != nil {
			pv.checkFileBindings(m.Name, t.Name, sf, string(f.Content))
			if !f.Verbatim {
				pv.checkOutputBindings(m.Name, t.Name, string(f.Content), lo.DDL, canonical)
			}
		}
		d.Files = append(d.Files, f)
		d.Lock.Objects[t.Name] = lo
	}
	slices.SortFunc(d.Files, func(a, b DumpFile) int { return strings.Compare(a.Path, b.Path) })

	return nil
}

// liveDumpFile is the file and lock entry of object t without history: the server's DDL
// by the transforms, with the portable places as variables and the placeholders of the
// previous file sf kept (keeper, whose conflicts stop the dump once every object is read).
func (e *Engine) liveDumpFile(ctx context.Context, facts *dumpFacts, d *Dump, t ddl.Table, sf *File,
	src, canonical, cluster string,
) (string, string, error) {
	dumped, err := e.serverFile(ctx, facts, t.Name, src, cluster, nil)
	if err != nil {
		return "", "", err
	}
	p := d.Portable
	live := liveObject{dumped: dumped, entry: ddl.LockDDL(canonical), canonical: canonical}
	if err := live.keepForeign(facts.graph.Objects[t.Name], facts.k.DB); err != nil {
		return "", "", fmt.Errorf("%s: %w", t.Name, err)
	}
	content, entry, err := p.take(t, live)
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", t.Name, err)
	}
	if p.dbVar == "" && ddl.NamesDatabase(content, facts.k.DB, facts.k.Objects, t.Name) {
		p.dbNamed = append(p.dbNamed, t.Name)
	}
	if live.foreignText {
		p.foreign = append(p.foreign, t.Name)
	}
	defer func() { p.sourceNames(t.Name, content, facts.k.DB) }()
	if sf == nil {
		return content, entry, nil
	}
	kept, keptEntry, bound, ok := p.keeper.keep(ctx, t.Name, sf, live, content, entry)
	if !ok {
		return content, entry, nil // refused at the end, with the other conflicts
	}
	content = kept
	p.adopt(t.Name, bound, p.keeper.seen)
	for _, name := range droppedVars(string(sf.Content), content) {
		p.Dropped = append(p.Dropped, DroppedVariable{Name: name, Object: t.Name})
	}

	return content, keptEntry, nil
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
		DB: facts.k.DB, Objects: facts.k.Objects, Name: name, OnCluster: cluster,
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

// excludeObjects drops from keep the objects that match a pattern of dump.exclude and
// returns them.
func excludeObjects(keep map[string]bool, patterns []string) ([]string, error) {
	var out []string
	for _, pat := range patterns {
		for name := range keep {
			ok, err := path.Match(pat, name)
			if err != nil {
				return nil, fmt.Errorf("dump.exclude pattern %q: %w", pat, err)
			}
			if ok && keep[name] {
				keep[name] = false
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)

	return out, nil
}

// checkExcludedRefs refuses a dump whose objects reference an excluded one of the same
// database: installed without it, they would fail or read nothing.
func checkExcludedRefs(d *Dump, patterns []string) error {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(d.Lock.Objects)) {
		for _, to := range slices.Sorted(maps.Keys(d.Lock.Objects[name].After)) {
			if slices.ContainsFunc(patterns, func(pat string) bool { ok, _ := path.Match(pat, to); return ok }) {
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

// dumpObjects selects the objects of the module from the resolved ownership.
func dumpObjects(m *Module, tables []ddl.Table, owners map[string]string, patterns []string) (map[string]bool, error) {
	keep := make(map[string]bool)
	for _, t := range tables {
		switch {
		case owners[t.Name] != "" && owners[t.Name] != m.Name, DefaultStateTables().Has(t.Name):
			continue
		case m.Prefix != "" && !strings.HasPrefix(t.Name, m.Prefix):
			continue
		}
		match := len(patterns) == 0
		for _, pat := range patterns {
			ok, err := path.Match(pat, t.Name)
			if err != nil {
				return nil, fmt.Errorf("objects pattern %q: %w", pat, err)
			}
			match = match || ok
		}
		keep[t.Name] = match
	}

	return keep, nil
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
