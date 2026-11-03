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

// DDLDiff is an object whose normalised DDL differs.
type DDLDiff struct {
	Object string `json:"object"`
	Source string `json:"source"`
	Target string `json:"target"`
}

// Diff compares the normalised DDL (docs/spec/TESTS_FORMAT.md) of all objects of the
// current databases of source and target; state tables (tables, zero value: the
// defaults) and .inner tables are excluded (docs/spec/CLI.md, "diff").
func Diff(ctx context.Context, source, target *sql.DB, tables StateTables) (*DiffReport, error) {
	d := DefaultStateTables()
	tables = StateTables{
		Versions:    cmp.Or(tables.Versions, d.Versions),
		Repeatables: cmp.Or(tables.Repeatables, d.Repeatables),
		Lock:        cmp.Or(tables.Lock, d.Lock),
	}
	src, err := normalisedDDL(ctx, source, tables)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	tgt, err := normalisedDDL(ctx, target, tables)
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
			rep.Different = append(rep.Different, DDLDiff{Object: n, Source: src[n], Target: t})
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

func normalisedDDL(ctx context.Context, db *sql.DB, st StateTables) (map[string]string, error) {
	name, err := ddl.CurrentDatabase(ctx, db)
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
		out[t.Name] = ddl.Normalise(raw, name)
	}

	return out, nil
}

// ErrDatabaseNotEmpty is returned by RefreshSchema when the database has objects.
var ErrDatabaseNotEmpty = errors.New("schema refresh needs an empty scratch database")

// RefreshSchema regenerates schema/ and schema.lock of a module (docs/spec/CLI.md,
// "schema refresh"): it installs the module (with its dependencies) from base, the
// modules at the base ref, then the Engine's modules (HEAD) on top, so that new
// migrations and changed repeatables run, and dumps the module. The Engine's database
// must be an empty scratch database; the caller creates and drops it. All phases are
// installed, including external ones, so that the dump is complete. A module missing
// at base is installed fresh from HEAD. With DumpConfig.DatabaseVar, that variable is
// set to the scratch database for the installs.
func (e *Engine) RefreshSchema(ctx context.Context, base fs.FS, module string) (*Dump, error) {
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return nil, err
	}
	if len(tables) > 0 {
		return nil, ErrDatabaseNotEmpty
	}
	opts := e.opts
	if v := opts.dump.DatabaseVar; v != "" {
		// The schema refers to its own database through the variable; here that is
		// the scratch database, which the dump turns back into the variable.
		name, err := ddl.CurrentDatabase(ctx, e.db)
		if err != nil {
			return nil, err
		}
		opts.vars = overrideVar{VarSource: opts.vars, name: v, value: name}
	}
	run := []RunOption{Modules(module), NoVerify(), NoLock()}
	head := &Engine{db: e.db, fsys: e.fsys, opts: opts}
	baseEng := &Engine{db: e.db, fsys: base, opts: opts}
	bp, err := baseEng.Load()
	switch {
	case errors.Is(err, ErrNoModules):
	case err != nil:
		return nil, fmt.Errorf("base: %w", err)
	case bp.Module(module) != nil:
		if _, err := baseEng.Install(ctx, run...); err != nil {
			return nil, fmt.Errorf("install base: %w", err)
		}
	}
	if _, err := head.Install(ctx, run...); err != nil {
		return nil, fmt.Errorf("install HEAD: %w", err)
	}

	return head.Dump(ctx, module)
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
