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

	"github.com/gchernikov/modhouse/internal/ddl"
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
// (Owners), the proof of the object graph against the server (GraphError), then Dump
// of each module in the order given. Without modules: every module
// with schema files. The caller creates and drops the scratch database.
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
	out := make([]*Dump, 0, len(modules))
	for _, m := range modules {
		d, err := head.Dump(ctx, m, Owners(owners))
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}

	return out, nil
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
