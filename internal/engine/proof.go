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

// proveWritten proves the dumps (docs/DESIGN.md, "Schema refresh"): the modules, with
// their schema/ and schema.lock as the dumps write them, are installed into a second
// scratch database, and every object of the dumps there is compared with the object of
// e's database (the history) by Diff, as check consistency compares its two databases;
// the lock entry of every object not kept verbatim, its placeholders expanded, is
// compared with the history too. A file kept verbatim that does not reproduce the
// history was edited without a migration (ProofError.Edited).
func (e *Engine) proveWritten(ctx context.Context, p *Project, dumps []*Dump, facts *dumpFacts) error {
	k := facts.k
	history, err := facts.canonicalSchema(ctx)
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
	err = e.installWritten(ctx, p, dumps, func(written *sql.DB) error {
		diff, err := diffFrom(ctx, e.db, written, history)
		if err != nil {
			return err
		}
		rep.add(diff, objects)

		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range dumps {
		// Preserve the diagnostic order by object name, independent of file paths.
		files := slices.SortedFunc(slices.Values(d.Files), func(a, b DumpFile) int {
			return cmp.Compare(a.Object, b.Object)
		})
		for _, f := range files {
			if f.Verbatim {
				continue
			}
			name := f.Object
			obj := d.Module + "/" + name
			entry, err := e.lockDDL(ctx, k, d.Lock.Objects[name].DDL)
			if err != nil {
				return fmt.Errorf("schema.lock of %s: %w", obj, err)
			}
			live, ok := history[name]
			if !ok {
				return fmt.Errorf("schema.lock of %s: object missing from the history database", obj)
			}
			if diff, err := compareDDL(ctx, k, obj+" (schema.lock)", live, entry); err != nil {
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
// the dumps write them, into a second scratch database, calls fn with it and drops it.
func (e *Engine) installWritten(ctx context.Context, p *Project, dumps []*Dump, fn func(*sql.DB) error) error {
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
	if err := proof.InstallScratch(ctx, Modules(modules...), oneByOne()); err != nil {
		return errors.Join(fmt.Errorf("install of the written schema: %w", err), drop())
	}

	return errors.Join(fn(db), drop())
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

// lockOrder plans the refreshed objects by the same order C as install, using
// the classes and edges of the new locks. Other modules are outside this proof.
func lockOrder(p *Project, dumps []*Dump) ([]*object, error) {
	set := &objectSet{byName: make(map[string]*object), byModule: make(map[string][]*object)}
	modules := make([]string, 0, len(dumps))
	for _, d := range dumps {
		modules = append(modules, d.Module)
		for name, lo := range d.Lock.Objects {
			if set.byName[name] != nil {
				return nil, fmt.Errorf("%w: duplicate object %s/%s", ErrReferenceCycle, d.Module, name)
			}
			o := &object{
				module: d.Module, name: name, kind: lo.Kind, after: slices.Sorted(maps.Keys(lo.After)),
				class: ddl.ClassOf{Class: ddl.Class(lo.Class)},
			}
			set.byName[name] = o
			set.byModule[d.Module] = append(set.byModule[d.Module], o)
		}
	}
	order, err := InstallOrder(p, modules...)
	if err != nil {
		return nil, err
	}
	body, tail, err := set.bootstrapOrder(order)
	if err != nil {
		return nil, err
	}
	var sorted []*object
	for _, m := range order {
		sorted = append(sorted, body[m]...)
	}
	sorted = append(sorted, tail...)
	// Order C sorts the body of each module separately. Reject a lock whose
	// cross-module edges contradict that order, rather than proving another order.
	rank := make(map[string]int, len(sorted))
	for i, o := range sorted {
		rank[o.name] = i
	}
	for i, o := range sorted {
		for _, to := range o.after {
			if j, ok := rank[to]; ok && j >= i {
				return nil, fmt.Errorf("%w: %s/%s references %s, which is not earlier in install order",
					ErrReferenceCycle, o.module, o.name, to)
			}
		}
	}
	return sorted, nil
}

// proveOrder drops the refreshed objects from the scratch database in reverse
// order C of their new locks, with check_referential_table_dependencies. The
// server independently refuses a drop while another object still depends on it.
func (e *Engine) proveOrder(ctx context.Context, p *Project, dumps []*Dump) error {
	sorted, err := lockOrder(p, dumps)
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
