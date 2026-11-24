package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/chsql"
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
	// changed are the objects not kept verbatim.
	changed map[string]bool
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
// (docs/spec/CLI.md, "dump"). It takes the objects of the current database that no
// other module declares (and that start with the module prefix, if it has one),
// skipping state tables and .inner tables; Objects narrows them further. An object
// keeps the schema file it has in the module (any folder); a new one goes to the root
// of schema/ (docs/DESIGN.md, "Naming and files"). A live database has no history: the
// files are the server's DDL by the built-in transforms, with no placeholder but the
// database variable.
func (e *Engine) Dump(ctx context.Context, module string, opts ...RunOption) (*Dump, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	f, err := e.dumpFacts(ctx)
	if err != nil {
		return nil, err
	}

	return e.dump(ctx, p, f, module, newRunOptions(opts), nil)
}

// dumpFacts are what a dump reads of the database, once for all the modules of schema
// refresh.
type dumpFacts struct {
	tables []ddl.Table
	k      *ddl.Canonicalizer // its DB is the current database
	// version is the version of the server and graph the object graph (schema.lock).
	version string
	graph   *ddl.Graph
	// defaults are default_replica_path and default_replica_name of the server
	// (serverReplicaDefaults).
	defaults server.ReplicaDefault
	// querySettings are the settings of a query (system.settings): in the SETTINGS of a
	// CREATE TABLE the server applies them and does not show them; the settings of the
	// table it shows.
	querySettings map[string]bool
}

func (e *Engine) dumpFacts(ctx context.Context) (*dumpFacts, error) {
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	f := &dumpFacts{}
	var err error
	if f.tables, err = ddl.Tables(ctx, e.db); err != nil {
		return nil, err
	}
	if f.k, err = ddl.NewCanonicalizer(ctx, e.db, nil); err != nil {
		return nil, err
	}
	if f.version, err = ddl.Version(ctx, e.db); err != nil {
		return nil, err
	}
	if f.graph, err = ddl.ReadGraph(ctx, e.db); err != nil {
		return nil, err
	}
	if err := ddl.MarkAggregates(ctx, e.db, f.graph); err != nil {
		return nil, err
	}
	if f.defaults, err = e.serverReplicaDefaults(ctx); err != nil {
		return nil, err
	}
	if f.querySettings, err = chsql.Set(ctx, e.db, "SELECT name FROM system.settings"); err != nil {
		return nil, fmt.Errorf("read system.settings: %w", err)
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
	keep, err := e.dumpObjects(p, m, f.tables, &ro)
	if err != nil {
		return nil, err
	}
	d := &Dump{
		Module: module, Partial: len(ro.objects) > 0,
		Lock: &SchemaLock{
			Version: project.LockVersion, ServerVersion: f.version, Migration: m.LastMigration(),
			Objects: map[string]project.LockObject{},
		},
		changed: map[string]bool{},
	}

	return d, e.dumpTables(ctx, m, f, keep, d, pv)
}

// dumpTables dumps the tables to keep of the current database into d: the files (at the
// path of the module's file of the object) and the lock entries with their class and
// references from the graph of f. With the history of schema refresh (pv) an unchanged
// object keeps its file and entry verbatim and a changed one comes from its definition
// (fromHistory).
func (e *Engine) dumpTables(ctx context.Context, m *Module, f *dumpFacts, keep map[string]bool, d *Dump,
	pv *provenance,
) error {
	k, g, db, defaults, facts := f.k, f.graph, f.k.DB, f.defaults, f
	var collect []string
	for _, t := range f.tables {
		if keep[t.Name] || t.Engine == "MaterializedView" {
			collect = append(collect, t.Name)
		}
	}
	classes := g.Classes(e.opts.classes)
	raw, err := ddl.Collect(ctx, e.db, collect)
	if err != nil {
		return err
	}
	for _, t := range f.tables {
		if !keep[t.Name] {
			continue
		}
		if why := project.NotFileName(t.Name); why != "" {
			return fmt.Errorf("%w: %q: %s", ErrNotFileName, t.Name, why)
		}
		canonical, err := k.Canonical(ctx, raw[t.Name])
		if err != nil {
			return fmt.Errorf("%s: %w", t.Name, err)
		}
		f := DumpFile{Object: t.Name, Kind: ddl.KindOf(t.Engine, raw[t.Name])}
		lo := project.LockObject{
			Kind: f.Kind, Class: string(classes[t.Name].Class), After: lockAfter(g.Objects[t.Name]),
		}
		if o := g.Objects[t.Name]; o != nil {
			lo.Unconfirmed, lo.TableFunctions, lo.Aggregates = o.Unconfirmed(), o.TableFunctions, o.Aggregates
		}
		sf := schemaFile(m, t.Name)
		f.Path = t.Name + ".sql"
		if sf != nil {
			f.Path = m.SchemaPath(sf)
		} else if old := pv.renamedFrom(m, t.Name); old != nil {
			// A renamed object moves to a file of its new name in the folder of its old one.
			f.Path = path.Join(path.Dir(m.SchemaPath(old)), f.Path)
		}
		lo.File = f.Path
		cluster := e.dumpCluster(f.Kind, t.Engine)
		var (
			old project.LockObject
			ok  bool
		)
		if pv != nil {
			old, ok = e.unchanged(ctx, k, m, sf, t.Name, canonical)
		}
		switch {
		case ok:
			f.Content, f.Verbatim, lo.DDL = sf.Content, true, old.DDL
			keepConfirmed(&lo, old)
		case pv != nil:
			content, entry, err := e.historyFile(ctx, pv, facts, m.Name, t.Name, raw[t.Name], canonical, cluster)
			if err != nil {
				return err
			}
			f.Content, lo.DDL = []byte(content), entry
		default:
			o := e.transformOptions(t.Name, db, k.Objects, cluster, e.opts.dumpRules)
			o.DefaultReplicaPath, o.DefaultReplicaName = defaults.Path, defaults.Name
			content := ddl.Transform(raw[t.Name], o)
			f.Content, lo.DDL = []byte(content), ddl.LockDDL(canonical, e.opts.dumpRules)
		}
		d.Files = append(d.Files, f)
		d.Lock.Objects[t.Name] = lo
	}
	slices.SortFunc(d.Files, func(a, b DumpFile) int { return strings.Compare(a.Path, b.Path) })
	for _, f := range d.Files {
		if !f.Verbatim {
			d.changed[f.Object] = true
		}
	}

	return nil
}

// historyFile returns the file and the lock entry of an object of schema refresh that is
// not kept verbatim: the statement that defined it, else its DDL on the server (raw)
// dumped with what the history adds (serverFile).
func (e *Engine) historyFile(ctx context.Context, pv *provenance, facts *dumpFacts, module, name, raw, canonical,
	cluster string,
) (string, string, error) {
	k := facts.k
	content, entry, err := pv.fromHistory(ctx, k, module, name, ddl.LockDDL(canonical, nil), cluster)
	if err != nil || content != "" {
		return content, entry, err
	}
	o := e.transformOptions(name, k.DB, k.Objects, cluster, nil)
	o.DefaultReplicaPath, o.DefaultReplicaName = facts.defaults.Path, facts.defaults.Name
	content, err = pv.serverFile(ctx, k, module, name, raw, o, facts)

	return content, entry, err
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

// dumpCluster is the cluster a dumped CREATE of the kind and engine gets ON CLUSTER for:
// "" on a single node and for objects a policy allows on_cluster for.
func (e *Engine) dumpCluster(kind, engine string) string {
	if e.opts.topology.IsCluster() && !project.Apply(e.opts.policies, kind, engine).Allows(project.RuleOnCluster) {
		return e.opts.topology.Cluster
	}

	return ""
}

func (e *Engine) transformOptions(name, db string, objects map[string]bool, cluster string, rules []ddl.Rule,
) ddl.TransformOptions {
	dc := e.opts.dump

	return ddl.TransformOptions{
		DB: db, Objects: objects, Name: name, OnCluster: cluster, ReplicatedArgs: dc.ReplicatedArgs,
		DatabaseVar: dc.DatabaseVar, Rules: rules,
	}
}

// unchanged returns the schema.lock entry of an object when its canonical DDL, its
// placeholders expanded with the values of this run and formatted by this server,
// equals live: the object did not change and keeps its file (sf) verbatim.
func (e *Engine) unchanged(ctx context.Context, k *ddl.Canonicalizer, m *Module, sf *File, name, live string,
) (project.LockObject, bool) {
	if sf == nil || m.Lock == nil {
		return project.LockObject{}, false
	}
	old, ok := m.Lock.Objects[name]
	if !ok {
		return project.LockObject{}, false
	}
	// An entry this run cannot compare (a variable it does not define, a text this
	// server does not format) counts as changed: the object is then taken from the
	// history, which proves its own result.
	want, err := e.lockDDL(ctx, k, old.DDL)
	if err != nil {
		e.opts.logger.DebugContext(ctx, "schema.lock entry not compared", "object", name, "error", err)

		return project.LockObject{}, false
	}
	same, err := k.Same(ctx, want, live)
	if err != nil {
		e.opts.logger.DebugContext(ctx, "schema.lock entry not compared", "object", name, "error", err)

		return project.LockObject{}, false
	}

	return old, same
}

// dumpObjects selects the objects of the module.
func (e *Engine) dumpObjects(p *Project, m *Module, tables []ddl.Table, ro *runOptions) (map[string]bool, error) {
	patterns := ro.objects
	all := &run{e: e, p: p} // no skipped tags: every object
	own := make(map[string]bool)
	for _, n := range all.declaredNames(m) {
		own[n] = true
	}
	declared := make(map[string]bool)
	for _, other := range p.Modules {
		if other.Name == m.Name {
			continue
		}
		for _, n := range all.declaredNames(other) {
			declared[n] = true
		}
	}
	keep := make(map[string]bool)
	for _, t := range tables {
		switch {
		case declared[t.Name], e.opts.tables.Has(t.Name):
			continue
		case !own[t.Name] && ro.owners[t.Name] != "" && ro.owners[t.Name] != m.Name:
			continue // created by another module (Owners)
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

// schemaFile is the file of the module that creates the object, nil when none.
func schemaFile(m *Module, name string) *File {
	for _, f := range m.Schema {
		for _, st := range sqlfile.Statements(string(f.Content)) {
			if c, ok := sqlfile.ParseCreateOf(st, name); ok {
				if c.Name == name {
					return f
				}

				break
			}
		}
	}

	return nil
}

// Write writes the files under schemaDir and the lock to lockPath ("" skips it). A full
// dump first removes the .sql files of schemaDir and its subfolders (and subfolders left
// empty); a partial dump keeps them and merges its objects into the existing lock.
func (d *Dump) Write(schemaDir, lockPath string) error {
	if !d.Partial {
		if err := clearSchemaDir(schemaDir); err != nil {
			return err
		}
	}
	for _, f := range d.Files {
		p := filepath.Join(schemaDir, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { //nolint:gosec // directories of the repository
			return err
		}
		if err := os.WriteFile(p, f.Content, 0o644); err != nil { //nolint:gosec // schema files are not secret
			return err
		}
	}
	if lockPath == "" {
		return nil
	}
	lock := d.Lock
	if d.Partial {
		merged, err := mergeLock(lockPath, d.Lock)
		if err != nil {
			return err
		}
		lock = merged
	}

	return os.WriteFile(lockPath, lock.Marshal(), 0o644) //nolint:gosec // schema.lock is not secret
}

func clearSchemaDir(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != dir && strings.HasPrefix(d.Name(), "."):
			return filepath.SkipDir
		case d.IsDir():
			dirs = append(dirs, p)
		case filepath.Ext(p) == ".sql":
			return os.Remove(p) //nolint:gosec // the schema directory of the repository
		}

		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range slices.Backward(dirs) {
		if d == dir {
			continue
		}
		if entries, err := os.ReadDir(d); err == nil && len(entries) == 0 {
			if err := os.Remove(d); err != nil {
				return err
			}
		}
	}

	return nil
}

func mergeLock(lockPath string, l *SchemaLock) (*SchemaLock, error) {
	data, err := os.ReadFile(lockPath)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	old, err := project.ParseLock(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", lockPath, err)
	}
	maps.Copy(old.Objects, l.Objects)
	old.ServerVersion = l.ServerVersion

	return old, nil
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
