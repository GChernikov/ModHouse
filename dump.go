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
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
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
	// Restore are the places of written files where the author must write a
	// placeholder: a password the server hides, a variable outside string literals
	// (docs/DESIGN.md, "Schema refresh"). Write writes the files anyway.
	Restore []Restore `json:"restore,omitempty"`
	// changed are the objects dumped from the server (not kept verbatim), by index of
	// Files.
	changed map[string]int
}

// Restore is a line of a dumped schema file that needs a placeholder by hand.
type Restore struct {
	Path   string `json:"path"` // relative to the schema directory
	Line   int    `json:"line"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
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
// of schema/ (docs/DESIGN.md, "Naming and files"). What the server cannot give back as
// a placeholder is taken from the sources of the object or listed in Dump.Restore.
func (e *Engine) Dump(ctx context.Context, module string, opts ...RunOption) (*Dump, error) {
	p, d, err := e.dump(ctx, module, newRunOptions(opts))
	if err != nil {
		return nil, err
	}
	e.bind(p, d)

	return d, nil
}

// dump is Dump without bind; with keepUnchanged (schema refresh) an object whose
// canonical DDL equals its schema.lock entry keeps its file and entry verbatim.
func (e *Engine) dump(ctx context.Context, module string, ro runOptions) (*Project, *Dump, error) {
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
		changed: map[string]int{},
	}
	var names []string
	for _, t := range tables {
		if keep[t.Name] {
			names = append(names, t.Name)
		}
	}
	err = e.dumpTables(ctx, m, names, g.Classes(e.opts.classConfig()), g, d, ro.keepUnchanged)

	return p, d, err
}

// dumpTables dumps the tables names of the current database into d: the files (at the
// path of the module's file of the object) and the lock entries with their class and
// references from g.
func (e *Engine) dumpTables(ctx context.Context, m *Module, names []string, classes map[string]ddl.ClassOf,
	g *ddl.Graph, d *Dump, keepUnchanged bool,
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
		f, err := e.dumpFile(t, raw[t.Name], db)
		if err != nil {
			return err
		}
		canonical, err := k.Canonical(ctx, raw[t.Name])
		if err != nil {
			return fmt.Errorf("%s: %w", t.Name, err)
		}
		lo := project.LockObject{
			Kind: f.Kind, Class: string(classes[t.Name].Class), After: lockAfter(g.Objects[t.Name]),
			DDL: ddl.LockDDL(canonical, e.opts.dumpRules),
		}
		sf := schemaFile(m, t.Name)
		if sf != nil {
			f.Path = m.SchemaPath(sf)
		} else {
			f.Path = t.Name + ".sql"
		}
		lo.File = f.Path
		if keepUnchanged {
			if old, ok := e.unchanged(ctx, k, m, sf, t.Name, canonical); ok {
				f.Content, f.Verbatim, lo.DDL = sf.Content, true, old.DDL
			}
		}
		if i, ok := d.changed[t.Name]; ok { // dumped again (sentinels)
			d.Files[i] = f
		} else {
			d.Files = append(d.Files, f)
			if !f.Verbatim {
				d.changed[t.Name] = len(d.Files) - 1
			}
		}
		d.Lock.Objects[t.Name] = lo
	}
	slices.SortFunc(d.Files, func(a, b DumpFile) int { return strings.Compare(a.Path, b.Path) })
	for i, f := range d.Files {
		if _, ok := d.changed[f.Object]; ok {
			d.changed[f.Object] = i
		}
	}

	return nil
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
	lookup := envsub.Lookup(func(string) (string, bool) { return "", false })
	if e.opts.vars != nil {
		lookup = e.opts.vars.LookupVar
	}
	expanded, err := sqlfile.Expand(old.DDL, lookup)
	if err != nil {
		return project.LockObject{}, false
	}
	want, err := k.Canonical(ctx, expanded)
	if err != nil {
		return project.LockObject{}, false
	}
	same, err := k.Same(ctx, want, live)

	return old, err == nil && same
}

// bind writes into the dumped (not verbatim) files and lock entries of d what the server
// cannot give back as a placeholder, from the sources of each object (ddl.Bindings), and
// lists what is left in d.Restore.
func (e *Engine) bind(p *Project, d *Dump) {
	lookup := envsub.Lookup(func(string) (string, bool) { return "", false })
	if e.opts.vars != nil {
		lookup = e.opts.vars.LookupVar
	}
	var all []string
	for _, m := range p.Modules {
		for _, f := range m.SQLFiles() {
			all = append(all, string(f.Content))
		}
	}
	projectBindings := ddl.SourceBindings(all...)
	m := p.Module(d.Module)
	d.Restore = nil
	for i, f := range d.Files {
		if f.Verbatim {
			continue
		}
		b := ddl.SourceBindings(objectSources(m, f.Object)...)
		content := b.Apply(string(f.Content), lookup)
		d.Files[i].Content = []byte(content)
		lo := d.Lock.Objects[f.Object]
		lo.DDL = ddl.Bindings{Settings: b.Settings}.Apply(lo.DDL, lookup) // the lock keeps '[HIDDEN]'
		d.Lock.Objects[f.Object] = lo
		for _, r := range ddl.Restores(content, projectBindings, lookup) {
			d.Restore = append(d.Restore, Restore{Path: f.Path, Line: r.Line, Text: r.Text, Reason: r.Reason})
		}
	}
}

// objectSources are the statements of the module that create or alter the object: in
// its schema file, its migrations (Up and Down) and repeatables, placeholders not
// expanded.
func objectSources(m *Module, name string) []string {
	var out []string
	for _, f := range m.SQLFiles() {
		src := string(f.Content)
		for _, st := range sqlfile.Statements(src) {
			if len(st.Tokens) == 0 {
				continue
			}
			if c, ok := sqlfile.ParseCreateOf(st, name); (ok && c.Name == name) || sqlfile.Alters(st, name) {
				out = append(out, src[st.Tokens[0].Off:st.Tokens[len(st.Tokens)-1].End])
			}
		}
	}

	return out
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

func (e *Engine) dumpFile(t ddl.Table, raw, db string) (DumpFile, error) {
	if why := project.NotFileName(t.Name); why != "" {
		return DumpFile{}, fmt.Errorf("%w: %q: %s", ErrNotFileName, t.Name, why)
	}
	kind := ddl.KindOf(t.Engine, raw)
	dc := e.opts.dump
	o := ddl.TransformOptions{
		DB: db, Name: t.Name, ReplicatedArgs: dc.ReplicatedArgs, DatabaseVar: dc.DatabaseVar, Rules: e.opts.dumpRules,
	}
	if e.opts.topology.IsCluster() && !project.Apply(e.opts.policies, kind, t.Engine).Exempts("on_cluster") {
		o.OnCluster = e.opts.topology.Cluster
	}
	content, err := ddl.Transform(raw, o)
	if err != nil {
		return DumpFile{}, err
	}

	return DumpFile{Object: t.Name, Kind: kind, Content: []byte(content)}, nil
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
