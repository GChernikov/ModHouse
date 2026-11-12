package modhouse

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
	// ran are the changed objects whose file is the schema file the install ran, byte
	// for byte: installing it again proves nothing.
	ran map[string]bool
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
	_, d, err := e.dump(ctx, module, newRunOptions(opts), nil)

	return d, err
}

// dump is Dump; with the history of schema refresh (pv) the objects come from it.
func (e *Engine) dump(ctx context.Context, module string, ro runOptions, pv *provenance) (*Project, *Dump, error) {
	if e.db == nil {
		return nil, nil, ErrNoDatabase
	}
	p, err := e.Load()
	if err != nil {
		return nil, nil, err
	}
	m := p.Module(module)
	if m == nil {
		return nil, nil, &UnknownModuleError{Name: module}
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return nil, nil, err
	}
	keep, err := e.dumpObjects(p, m, tables, &ro)
	if err != nil {
		return nil, nil, err
	}
	version, g, err := e.lockFacts(ctx)
	if err != nil {
		return nil, nil, err
	}
	d := &Dump{
		Module: module, Partial: len(ro.objects) > 0,
		Lock: &SchemaLock{
			Version: project.LockVersion, ServerVersion: version, Objects: map[string]project.LockObject{},
		},
		changed: map[string]bool{}, ran: map[string]bool{},
	}
	var names []string
	for _, t := range tables {
		if keep[t.Name] {
			names = append(names, t.Name)
		}
	}
	defaults, err := e.replicaDefaults(ctx)
	if err != nil {
		return nil, nil, err
	}
	err = e.dumpTables(ctx, m, names, g.Classes(e.opts.classConfig()), g, d, pv, defaults)

	return p, d, err
}

// dumpTables dumps the tables names of the current database into d: the files (at the
// path of the module's file of the object) and the lock entries with their class and
// references from g. With the history of schema refresh (pv) an unchanged object keeps
// its file and entry verbatim and a changed one comes from its definition (fromHistory).
// defaults are the server's default_replica_path and default_replica_name (replicaDefaults).
func (e *Engine) dumpTables(ctx context.Context, m *Module, names []string, classes map[string]ddl.ClassOf,
	g *ddl.Graph, d *Dump, pv *provenance, defaults [2]string,
) error {
	db, err := ddl.CurrentDatabase(ctx, e.db)
	if err != nil {
		return err
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return err
	}
	collect := slices.Clone(names)
	for _, t := range tables {
		if t.Engine == "MaterializedView" {
			collect = append(collect, t.Name)
		}
	}
	raw, err := ddl.Collect(ctx, e.db, collect)
	if err != nil {
		return err
	}
	k, err := ddl.NewCanonicalizer(ctx, e.db, nil)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if !slices.Contains(names, t.Name) {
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
		sf := schemaFile(m, t.Name)
		if sf != nil {
			f.Path = m.SchemaPath(sf)
		} else {
			f.Path = t.Name + ".sql"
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
		case pv != nil:
			content, entry, ran, err := pv.fromHistory(ctx, k, m.Name, t.Name, ddl.LockDDL(canonical, nil), cluster)
			if err != nil {
				return err
			}
			d.ran[t.Name] = ran
			if content == "" {
				o := e.transformOptions(t.Name, db, k.Objects, cluster, nil)
				o.ReplicaDefaults, o.Defined = defaults, pv.defined(t.Name)
				content = ddl.Transform(raw[t.Name], o)
			}
			f.Content, lo.DDL = []byte(content), entry
		default:
			o := e.transformOptions(t.Name, db, k.Objects, cluster, e.opts.dumpRules)
			o.ReplicaDefaults = defaults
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

// replicaDefaults are default_replica_path and default_replica_name of the connected
// server, read only for dump.replicated_args "omit".
func (e *Engine) replicaDefaults(ctx context.Context) ([2]string, error) {
	if e.opts.dump.ReplicatedArgs != ddl.OmitReplicatedArgs {
		return [2]string{}, nil
	}
	hosts, err := server.ReplicaDefaults(ctx, e.db, "")
	if err != nil {
		return [2]string{}, err
	}
	for _, d := range hosts {
		return d, nil
	}

	return [2]string{}, nil
}

// dumpCluster is the cluster a dumped CREATE of the kind and engine gets ON CLUSTER for:
// "" on a single node and for objects exempt from on_cluster.
func (e *Engine) dumpCluster(kind, engine string) string {
	if e.opts.topology.IsCluster() && !project.Apply(e.opts.policies, kind, engine).Exempts("on_cluster") {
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

// lockFacts are the server version and the object graph of the database.
func (e *Engine) lockFacts(ctx context.Context) (string, *ddl.Graph, error) {
	version, err := ddl.Version(ctx, e.db)
	if err != nil {
		return "", nil, err
	}
	g, err := ddl.ReadGraph(ctx, e.db)

	return version, g, err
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
	st := e.opts.tables
	keep := make(map[string]bool)
	for _, t := range tables {
		switch {
		case declared[t.Name], t.Name == st.Versions, t.Name == st.Repeatables, t.Name == st.Lock:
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
