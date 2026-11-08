package modhouse

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// DiffReport is the result of Diff.
type DiffReport struct {
	Matching   int       `json:"matching"`
	OnlySource []string  `json:"only_source"`
	OnlyTarget []string  `json:"only_target"`
	Different  []DDLDiff `json:"different"`
}

// OK reports whether the databases have the same objects with the same DDL.
func (r *DiffReport) OK() bool {
	return len(r.OnlySource) == 0 && len(r.OnlyTarget) == 0 && len(r.Different) == 0
}

// DDLDiff is an object whose canonical DDL differs.
type DDLDiff struct {
	Object string `json:"object"`
	Source string `json:"source"`
	Target string `json:"target"`
	// Diff are the lines of Source and Target (ddl.LineDiff): "- " source, "+ " target.
	Diff string `json:"diff"`
}

// Diff compares the canonical DDL (docs/spec/TESTS_FORMAT.md) of all objects of the
// current databases of source and target, both formatted by the source server; state
// tables (tables, zero value: the defaults) and .inner tables are excluded
// (docs/spec/CLI.md, "diff").
func Diff(ctx context.Context, source, target *sql.DB, tables StateTables) (*DiffReport, error) {
	d := DefaultStateTables()
	tables = StateTables{
		Versions:    cmp.Or(tables.Versions, d.Versions),
		Repeatables: cmp.Or(tables.Repeatables, d.Repeatables),
		Lock:        cmp.Or(tables.Lock, d.Lock),
	}
	src, err := canonicalDDL(ctx, source, source, tables)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	k := &ddl.Canonicalizer{Conn: source}
	tgt, err := canonicalDDL(ctx, target, source, tables)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	rep := &DiffReport{OnlySource: []string{}, OnlyTarget: []string{}, Different: []DDLDiff{}}
	names := slices.Sorted(maps.Keys(src))
	for _, n := range names {
		t, ok := tgt[n]
		switch {
		case !ok:
			rep.OnlySource = append(rep.OnlySource, n)
		case t != src[n]:
			same, err := k.Same(ctx, src[n], t)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", n, err)
			}
			if same {
				rep.Matching++

				continue
			}
			rep.Different = append(rep.Different, DDLDiff{
				Object: n, Source: src[n], Target: t,
				Diff: ddl.LineDiff(src[n], t),
			})
		default:
			rep.Matching++
		}
	}
	for _, n := range slices.Sorted(maps.Keys(tgt)) {
		if _, ok := src[n]; !ok {
			rep.OnlyTarget = append(rep.OnlyTarget, n)
		}
	}

	return rep, nil
}

// canonicalDDL returns the canonical DDL of the objects of the current database of db,
// formatted by the server of formatter.
func canonicalDDL(ctx context.Context, db, formatter *sql.DB, st StateTables) (map[string]string, error) {
	k, err := ddl.NewCanonicalizer(ctx, db, formatter)
	if err != nil {
		return nil, err
	}
	tables, err := ddl.Tables(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(tables))
	for _, t := range tables {
		if t.Name == st.Versions || t.Name == st.Repeatables || t.Name == st.Lock {
			continue
		}
		raw, err := ddl.ShowCreate(ctx, db, t.Name)
		if err != nil {
			return nil, err
		}
		if out[t.Name], err = k.Canonical(ctx, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
	}

	return out, nil
}

// ErrDatabaseNotEmpty is returned by InstallScratch and RefreshSchema when the database
// has objects.
var ErrDatabaseNotEmpty = errors.New("needs an empty scratch database")

// RefreshSchema regenerates schema/ and schema.lock of a module (docs/spec/CLI.md,
// "schema refresh"): RefreshSchemas of the module.
func (e *Engine) RefreshSchema(ctx context.Context, base fs.FS, module string) (*Dump, error) {
	ds, err := e.RefreshSchemas(ctx, base, module)
	if err != nil {
		return nil, err
	}

	return ds[0], nil
}

// RefreshSchemas regenerates schema/ and schema.lock of several modules with one
// scratch install (docs/spec/CLI.md, "schema refresh"): InstallScratch of the modules
// (with their dependencies) from base, recording which module created each object
// (Owners), the proof of the object graph against the server (GraphError), then the
// dump of each module in the order given. An object whose canonical DDL equals its
// schema.lock entry keeps its file and entry verbatim; the others are dumped, from a
// second install with sentinel values (WithScratch) when the sources have variables
// (docs/DESIGN.md, "Schema refresh"). Without modules: every module with schema files.
// The caller creates and drops the scratch database.
func (e *Engine) RefreshSchemas(ctx context.Context, base fs.FS, modules ...string) ([]*Dump, error) {
	if len(modules) == 0 {
		p, err := e.Load()
		if err != nil {
			return nil, err
		}
		for _, m := range p.Modules {
			if len(m.SchemaFiles()) > 0 {
				modules = append(modules, m.Name)
			}
		}
		if len(modules) == 0 {
			return nil, ErrNoSchema
		}
	}
	owners := make(map[string]string)
	if err := e.InstallScratch(ctx, base, Modules(modules...), Owners(owners)); err != nil {
		return nil, err
	}
	head, err := e.scratchEngine(ctx)
	if err != nil {
		return nil, err
	}
	if err := head.proveGraph(ctx); err != nil {
		return nil, err
	}
	ro := newRunOptions([]RunOption{Owners(owners)})
	ro.keepUnchanged = true
	var (
		p       *Project
		out     = make([]*Dump, 0, len(modules))
		changed bool
	)
	for _, m := range modules {
		var d *Dump
		if p, d, err = head.dump(ctx, m, ro); err != nil {
			return nil, err
		}
		out = append(out, d)
		changed = changed || len(d.changed) > 0
	}
	if changed {
		if err := e.redumpWithSentinels(ctx, head, base, modules, p, out); err != nil {
			return nil, err
		}
	}
	for _, d := range out {
		head.bind(p, d)
		// The version that wrote the entries: kept when every entry is kept.
		if m := p.Module(d.Module); len(d.changed) == 0 && m.Lock != nil {
			d.Lock.ServerVersion = m.Lock.ServerVersion
		}
	}
	if err := e.proveOrder(ctx, out); err != nil {
		return nil, err
	}

	return out, nil
}

// proveOrder drops the objects of the dumps from the scratch database in the reverse of
// the order their schema.lock gives (After), with check_referential_table_dependencies:
// a refusal (*ddl.UnprovedOrderError) is an object that depends on another without an
// edge in the lock, which install could create before it.
func (e *Engine) proveOrder(ctx context.Context, dumps []*Dump) error {
	var nodes []*object
	for _, d := range dumps {
		for name, lo := range d.Lock.Objects {
			nodes = append(nodes, &object{
				module: d.Module, name: name, kind: lo.Kind, after: slices.Sorted(maps.Keys(lo.After)),
			})
		}
	}
	sorted, err := topo(nodes, func(a, b *object) int { return strings.Compare(a.name, b.name) })
	if err != nil {
		return err
	}
	drops := make([]ddl.Dropped, 0, len(sorted))
	for _, o := range slices.Backward(sorted) {
		drops = append(drops, ddl.Dropped{Name: o.name, Kind: o.kind})
	}
	on := ""
	if e.opts.topology.IsCluster() {
		on = " ON CLUSTER " + sqlfile.QuoteString(e.opts.topology.Cluster)
	}
	settings, err := state.DDLSettings(e.opts.topology.IsCluster(), e.opts.topology.Settings)
	if err != nil {
		return err
	}

	return ddl.DropInOrder(ctx, e.db, drops, on, settings) //nolint:wrapcheck // names the object
}

// ErrNoScratch is returned by RefreshSchemas when objects changed, the sources have
// variables and the Engine has no WithScratch.
var ErrNoScratch = errors.New("schema refresh needs a second scratch database (WithScratch): " +
	"objects changed and the sources have variables")

// redumpWithSentinels dumps the changed objects again from an install with sentinel
// values when the sources have variables; a dictionary with a variable in a string
// literal needs a server that loads dictionaries on first use.
func (e *Engine) redumpWithSentinels(ctx context.Context, head *Engine, base fs.FS, modules []string, p *Project,
	dumps []*Dump,
) error {
	vars, dict, err := e.sourceVars(base)
	if err != nil || !vars {
		return err
	}
	if dict != "" && !server.LazyDictionaries(ctx, head.db) {
		return fmt.Errorf("%w (%s)", ErrEagerDictionaries, dict)
	}

	return head.sentinelDump(ctx, base, modules, p, dumps)
}

// sentinelDump installs the modules again into a second scratch database with sentinel
// values for the placeholders inside string literals and dumps the changed objects of
// the dumps from there: their placeholders come back without guessing. Classes and
// references stay those of the first install (e's database).
func (e *Engine) sentinelDump(ctx context.Context, base fs.FS, modules []string, p *Project, dumps []*Dump,
) (err error) {
	if e.opts.scratch == nil {
		return ErrNoScratch
	}
	db, drop, err := e.opts.scratch(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, drop()) }()
	sen := &Engine{db: db, fsys: e.fsys, opts: e.opts}
	sen.opts.sentinels = true
	if err := sen.InstallScratch(ctx, base, Modules(modules...)); err != nil {
		return fmt.Errorf("install with sentinel values: %w", err)
	}
	sh, err := sen.scratchEngine(ctx)
	if err != nil {
		return err
	}
	_, g, err := e.lockFacts(ctx)
	if err != nil {
		return err
	}
	classes := g.Classes(e.opts.classConfig())
	for _, d := range dumps {
		names := slices.Sorted(maps.Keys(d.changed))
		if err := sh.dumpTables(ctx, p.Module(d.Module), names, classes, g, d, false); err != nil {
			return err
		}
	}

	return nil
}

// sourceVars reports whether a SQL file of the project or of base (nil: none) has a
// placeholder other than DumpConfig.DatabaseVar, and the first file (by module and
// path) that creates a dictionary with such a placeholder inside a string literal,
// which the install with sentinel values gives a sentinel.
func (e *Engine) sourceVars(base fs.FS) (bool, string, error) {
	p, err := e.Load()
	if err != nil {
		return false, "", err
	}
	projects := []*Project{p}
	if base != nil {
		bp, err := (&Engine{fsys: base, opts: e.opts}).Load()
		switch {
		case errors.Is(err, ErrNoModules):
		case err != nil:
			return false, "", fmt.Errorf("base: %w", err)
		default:
			projects = append(projects, bp)
		}
	}
	vars, dict := false, ""
	for _, p := range projects {
		for _, m := range p.Modules {
			for _, f := range m.SQLFiles() {
				if !slices.ContainsFunc(envsub.Scan(string(f.Content)), e.isVar) {
					continue
				}
				vars = true
				if dict == "" && quotedDictionaryVar(string(f.Content), e.isVar) {
					dict = f.Path
				}
			}
		}
	}

	return vars, dict, nil
}

// isVar reports whether a placeholder is a variable of the sources (not the database).
func (e *Engine) isVar(ph envsub.Placeholder) bool { return ph.Name != e.opts.dump.DatabaseVar }

// quotedDictionaryVar reports whether a CREATE DICTIONARY of src has a placeholder that
// isVar accepts inside a string literal.
func quotedDictionaryVar(src string, isVar func(envsub.Placeholder) bool) bool {
	for _, s := range sqlfile.Statements(src) {
		if c, ok := sqlfile.ParseCreate(s); !ok || c.Kind != sqlfile.Dictionary {
			continue
		}
		for _, t := range s.Tokens {
			if t.Kind == sqlfile.String && slices.ContainsFunc(envsub.Scan(t.Text), isVar) {
				return true
			}
		}
	}

	return false
}

// sentinel is the lookup of the sentinel install: ddl.Sentinel for every defined
// variable except DumpConfig.DatabaseVar.
func (e *Engine) sentinel(name string) (string, bool) {
	v, ok := e.opts.vars.LookupVar(name)
	if !ok || name == e.opts.dump.DatabaseVar {
		return v, ok
	}

	return ddl.Sentinel(name), true
}

// ErrNoSchema is returned by RefreshSchemas when no module has schema files.
var ErrNoSchema = errors.New("no module has schema files")

// InstallScratch installs the selected modules (with their dependencies) into the
// Engine's database, which must be an empty scratch database: first from base, the
// modules at an earlier revision (nil or without the modules: skipped), then the
// Engine's modules on top, so that new migrations and changed repeatables run. Every
// object is installed unless SkipTags is given, in order C by the references of the
// schema files (schema.lock is what schema refresh writes). With DumpConfig.DatabaseVar, that
// variable is set to the scratch database. No verify, no lock. Used by schema refresh
// and check consistency.
func (e *Engine) InstallScratch(ctx context.Context, base fs.FS, opts ...RunOption) error {
	if e.db == nil {
		return ErrNoDatabase
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return err
	}
	if len(tables) > 0 {
		return ErrDatabaseNotEmpty
	}
	head, err := e.scratchEngine(ctx)
	if err != nil {
		return err
	}
	run := append(slices.Clone(opts), NoVerify(), NoLock(), sourceOrder())
	if base != nil {
		baseEng := &Engine{db: e.db, fsys: base, opts: head.opts}
		bp, err := baseEng.Load()
		switch {
		case errors.Is(err, ErrNoModules):
		case err != nil:
			return fmt.Errorf("base: %w", err)
		default:
			var present []string
			for _, m := range newRunOptions(opts).modules {
				if bp.Module(m) != nil {
					present = append(present, m)
				}
			}
			if len(present) > 0 || len(newRunOptions(opts).modules) == 0 {
				if _, err := baseEng.Install(ctx, append(run, Modules(present...))...); err != nil {
					return fmt.Errorf("install base: %w", err)
				}
			}
		}
	}
	if _, err := head.Install(ctx, run...); err != nil {
		return fmt.Errorf("install HEAD: %w", err)
	}

	return nil
}

// scratchEngine returns the Engine with DumpConfig.DatabaseVar set to the current
// database: the schema refers to its own database through the variable, here the
// scratch database (which a dump turns back into the variable).
func (e *Engine) scratchEngine(ctx context.Context) (*Engine, error) {
	opts := e.opts
	if v := opts.dump.DatabaseVar; v != "" {
		name, err := ddl.CurrentDatabase(ctx, e.db)
		if err != nil {
			return nil, err
		}
		opts.vars = overrideVar{VarSource: opts.vars, name: v, value: name}
	}

	return &Engine{db: e.db, fsys: e.fsys, opts: opts}, nil
}

// overrideVar defines one variable on top of a VarSource (which may be nil).
type overrideVar struct {
	VarSource

	name, value string
}

func (o overrideVar) LookupVar(name string) (string, bool) {
	if name == o.name {
		return o.value, true
	}
	if o.VarSource == nil {
		return "", false
	}

	return o.VarSource.LookupVar(name)
}
