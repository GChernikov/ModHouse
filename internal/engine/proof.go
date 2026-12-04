package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// dropRank orders the creation proveOrder reverses: passive objects, triggers, then
// initiators (as install does).
func dropRank(o *object) int {
	switch o.class.Class {
	case ddl.Passive:
		return 0
	case ddl.Initiator:
		return 2
	default:
		return 1
	}
}

// proveWritten proves the dumps (docs/DESIGN.md, "Schema refresh"): the modules, with
// their schema/ and schema.lock as the dumps write them, are installed into a second
// scratch database, and every object of the dumps there is compared with the object of
// e's database (the history) by Diff, as check consistency compares its two databases,
// the arguments of parameterised views the server hides compared from the statements
// of both installs (CheckViewArgs, history the scripts of e's install);
// the lock entry of every object not kept verbatim, its placeholders expanded, is
// compared with the history too. A file kept verbatim that does not reproduce the
// history was edited without a migration (ProofError.Edited).
func (e *Engine) proveWritten(ctx context.Context, p *Project, dumps []*Dump, history []sqlfile.Script) error {
	k, err := ddl.NewCanonicalizer(ctx, e.db, nil)
	if err != nil {
		return err
	}
	rep := &ProofError{Edited: map[string]string{}}
	objects := make(map[string]string) // object → module/object
	for _, d := range dumps {
		dir := path.Join(p.Module(d.Module).Dir, project.SchemaDir)
		for _, f := range d.Files {
			objects[f.Object] = d.Module + "/" + f.Object
			if f.Verbatim {
				rep.Edited[d.Module+"/"+f.Object] = path.Join(dir, f.Path)
			}
		}
	}
	err = e.installWritten(ctx, p, dumps, func(written *sql.DB, scripts []sqlfile.Script) error {
		diff, err := Diff(ctx, e.db, written)
		if err != nil {
			return err
		}
		if err := e.CheckViewArgs(ctx, diff, e.db, history, scripts); err != nil {
			return err
		}
		rep.add(diff, objects)

		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range dumps {
		for _, name := range slices.Sorted(maps.Keys(d.changed)) {
			obj := d.Module + "/" + name
			entry, err := e.lockDDL(ctx, k, d.Lock.Objects[name].DDL)
			if err != nil {
				return fmt.Errorf("schema.lock of %s: %w", obj, err)
			}
			raw, err := ddl.ShowCreate(ctx, e.db, name)
			if err != nil {
				return err
			}
			history, err := k.Canonical(ctx, raw)
			if err != nil {
				return fmt.Errorf("%s: %w", obj, err)
			}
			if diff, err := compareDDL(ctx, k, obj+" (schema.lock)", history, entry); err != nil {
				return err
			} else if diff != nil {
				rep.Diffs = append(rep.Diffs, *diff)
			}
		}
	}
	if !rep.empty() {
		return rep
	}

	return nil
}

// installWritten installs the modules of dumps, with their schema/ and schema.lock as
// the dumps write them, into a second scratch database, calls fn with it and the scripts
// the install ran, and drops it.
func (e *Engine) installWritten(ctx context.Context, p *Project, dumps []*Dump,
	fn func(*sql.DB, []sqlfile.Script) error,
) error {
	if e.opts.scratch == nil {
		return ErrNoScratch
	}
	fsys, err := writtenFS(e.fsys, p, dumps)
	if err != nil {
		return err
	}
	db, drop, err := e.opts.scratch(ctx)
	if err != nil {
		return err
	}
	modules := make([]string, len(dumps))
	for i, d := range dumps {
		modules[i] = d.Module
	}
	proof := &Engine{db: db, fsys: fsys, opts: e.opts}
	var scripts []sqlfile.Script
	if err := proof.InstallScratch(ctx, Modules(modules...), oneByOne(), RecordHistory(&scripts)); err != nil {
		return errors.Join(fmt.Errorf("install of the written schema: %w", err), drop())
	}

	return errors.Join(fn(db, scripts), drop())
}

// writtenFS is fsys with schema/ and schema.lock of the modules of dumps as the dumps
// write them.
func writtenFS(fsys fs.FS, p *Project, dumps []*Dump) (fstest.MapFS, error) {
	out := fstest.MapFS{}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// The folder of a consumer, or a link to nothing (rule test_layout): not the
			// schema.
			if info, err := fs.Stat(fsys, name); err != nil || info.IsDir() {
				return nil //nolint:nilerr // see above
			}
		}
		data, err := fs.ReadFile(fsys, name)
		out[name] = &fstest.MapFile{Data: data}

		return err
	})
	if err != nil {
		return nil, err
	}
	for _, d := range dumps {
		dir := p.Module(d.Module).Dir
		schema := path.Join(dir, project.SchemaDir) + "/"
		for name := range out {
			if strings.HasPrefix(name, schema) && path.Ext(name) == ".sql" {
				delete(out, name)
			}
		}
		for _, f := range d.Files {
			out[schema+f.Path] = &fstest.MapFile{Data: f.Content}
		}
		out[path.Join(dir, project.LockFile)] = &fstest.MapFile{Data: d.Lock.Marshal()}
	}

	return out, nil
}

// proveOrder drops the objects of the dumps from the scratch database in the reverse of
// the order their schema.lock gives (After), with check_referential_table_dependencies:
// a refusal (*ddl.UnprovedOrderError) is an object that depends on another without an
// edge in the lock, which install could create before it. As install creates the
// initiators last, they are dropped first.
func (e *Engine) proveOrder(ctx context.Context, dumps []*Dump) error {
	var nodes []*object
	for _, d := range dumps {
		for name, lo := range d.Lock.Objects {
			nodes = append(nodes, &object{
				module: d.Module, name: name, kind: lo.Kind, after: slices.Sorted(maps.Keys(lo.After)),
				class: ddl.ClassOf{Class: ddl.Class(lo.Class)},
			})
		}
	}
	sorted, err := topo(nodes, func(a, b *object) int {
		return cmp.Or(cmp.Compare(dropRank(a), dropRank(b)), cmp.Compare(a.name, b.name))
	})
	if err != nil {
		return err
	}
	drops := make([]ddl.Dropped, 0, len(sorted))
	for _, o := range slices.Backward(sorted) {
		drops = append(drops, ddl.Dropped{Name: o.name, Kind: o.kind})
	}
	on := ""
	if c := e.opts.topology.OnCluster(); c != "" {
		on = " ON CLUSTER " + sqlfile.QuoteString(c)
	}
	return ddl.DropInOrder(ctx, e.db, drops, on, e.opts.ddlSettings) //nolint:wrapcheck // names the object
}
