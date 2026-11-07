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
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// ErrHiddenPassword is returned by Dump when ClickHouse redacted a password that no
// DumpConfig.Replace rule turns into a variable.
var ErrHiddenPassword = ddl.ErrHiddenPassword

// SchemaLock is the content of schema.lock (docs/spec/MODULE_FORMAT.md).
type SchemaLock = project.Lock

// Dump is the result of Engine.Dump: schema files and schema.lock of one module.
type Dump struct {
	Module string      `json:"module"`
	Files  []DumpFile  `json:"files"`
	Lock   *SchemaLock `json:"-"`
	// Partial is set when Objects limited the dump; Write then keeps other files.
	Partial bool `json:"partial"`
}

// DumpFile is one generated schema file.
type DumpFile struct {
	Path    string `json:"path"` // relative to the schema directory, e.g. "users.sql"
	Object  string `json:"object"`
	Kind    string `json:"kind"`
	Content []byte `json:"-"`
}

// Dump generates schema files and schema.lock of a module from the live database
// (docs/spec/CLI.md, "dump"). It takes the objects of the current database that no
// other module declares (and that start with the module prefix, if it has one),
// skipping state tables and .inner tables; Objects narrows them further. An object
// keeps the schema file it has in the module (any folder); a new one goes to the root
// of schema/ (docs/DESIGN.md, "Naming and files").
func (e *Engine) Dump(ctx context.Context, module string, opts ...RunOption) (*Dump, error) {
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	if err := checkDumpVars(e.dumpVars()); err != nil {
		return nil, err
	}
	ro := newRunOptions(opts)
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	m := p.Module(module)
	if m == nil {
		return nil, &UnknownModuleError{Name: module}
	}
	db, err := ddl.CurrentDatabase(ctx, e.db)
	if err != nil {
		return nil, err
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return nil, err
	}
	keep, err := e.dumpObjects(p, m, tables, &ro)
	if err != nil {
		return nil, err
	}
	var collect []string
	for _, t := range tables {
		if keep[t.Name] || t.Engine == "MaterializedView" {
			collect = append(collect, t.Name)
		}
	}
	raw, err := ddl.Collect(ctx, e.db, collect)
	if err != nil {
		return nil, err
	}
	k, err := ddl.NewCanonicalizer(ctx, e.db, nil)
	if err != nil {
		return nil, err
	}
	version, g, err := e.lockFacts(ctx)
	if err != nil {
		return nil, err
	}
	classes := g.Classes(e.opts.classConfig())

	d := &Dump{
		Module: module, Partial: len(ro.objects) > 0,
		Lock: &SchemaLock{
			Version: project.LockVersion, ServerVersion: version, Objects: map[string]project.LockObject{},
		},
	}
	var hidden []string
	for _, t := range tables {
		if !keep[t.Name] {
			continue
		}
		f, err := e.dumpFile(t, raw[t.Name], db)
		if errors.Is(err, ErrHiddenPassword) {
			hidden = append(hidden, t.Name)

			continue
		}
		if err != nil {
			return nil, err
		}
		f.Path = filePath(m, t.Name)
		d.Files = append(d.Files, f)
		lo, err := e.lockObject(ctx, k, t, raw[t.Name], g, classes)
		if err != nil {
			return nil, err
		}
		lo.Kind, lo.File = f.Kind, f.Path
		d.Lock.Objects[t.Name] = lo
	}
	if len(hidden) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrHiddenPassword, list(hidden))
	}
	slices.SortFunc(d.Files, func(a, b DumpFile) int { return strings.Compare(a.Path, b.Path) })

	return d, nil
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

// lockObject is the schema.lock entry of a table: kind, class, references, canonical
// DDL.
func (e *Engine) lockObject(ctx context.Context, k *ddl.Canonicalizer, t ddl.Table, raw string, g *ddl.Graph,
	classes map[string]ddl.ClassOf,
) (project.LockObject, error) {
	canonical, err := k.Canonical(ctx, raw)
	if err != nil {
		return project.LockObject{}, fmt.Errorf("%s: %w", t.Name, err)
	}

	return project.LockObject{
		Class: string(classes[t.Name].Class), After: lockAfter(g.Objects[t.Name]),
		DDL: ddl.LockDDL(canonical, e.opts.dumpRules, e.dumpVars()),
	}, nil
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

// checkDumpVars reports variables of dump.vars that are empty (their placeholders
// would silently disappear from the dump) or share a value.
func checkDumpVars(vars []ddl.Var) error {
	byValue := make(map[string][]string)
	var empty []string
	for _, v := range vars {
		if v.Value == "" {
			empty = append(empty, v.Name)

			continue
		}
		byValue[v.Value] = append(byValue[v.Value], v.Name)
	}
	if len(empty) > 0 {
		return fmt.Errorf("%w: %s", ErrEmptyDumpVar, list(empty))
	}
	var groups []string
	for _, names := range byValue {
		if len(names) > 1 {
			groups = append(groups, strings.Join(names, " = "))
		}
	}
	if len(groups) > 0 {
		slices.Sort(groups)

		return fmt.Errorf("%w: %s", ErrAmbiguousVars, list(groups))
	}

	return nil
}

func (e *Engine) dumpFile(t ddl.Table, raw, db string) (DumpFile, error) {
	if why := project.NotFileName(t.Name); why != "" {
		return DumpFile{}, fmt.Errorf("%w: %q: %s", ErrNotFileName, t.Name, why)
	}
	kind := ddl.KindOf(t.Engine, raw)
	dc := e.opts.dump
	o := ddl.TransformOptions{
		DB: db, Name: t.Name, ReplicatedArgs: dc.ReplicatedArgs, DatabaseVar: dc.DatabaseVar, Rules: e.opts.dumpRules,
		Vars: e.dumpVars(),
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

// filePath is the path of an object's schema file relative to schema/: the file of the
// module that creates it, or <object>.sql at the root.
func filePath(m *Module, name string) string {
	for _, f := range m.Schema {
		for _, st := range sqlfile.Statements(string(f.Content)) {
			if c, ok := sqlfile.ParseCreateOf(st, name); ok {
				if c.Name == name {
					return m.SchemaPath(f)
				}

				break
			}
		}
	}

	return name + ".sql"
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
