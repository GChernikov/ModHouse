package modhouse

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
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

// proveWritten compares every changed object of dumps with the object of e's database (the
// history), canonical DDL formatted by e's server: its lock entry with the placeholders
// expanded, and, unless its file is the schema file the install ran, the object an
// install of the modules with their schema/ and schema.lock as the dumps write them
// creates in a second scratch database.
func (e *Engine) proveWritten(ctx context.Context, p *Project, dumps []*Dump) error {
	k, err := ddl.NewCanonicalizer(ctx, e.db, nil)
	if err != nil {
		return err
	}
	history, err := canonicalDDL(ctx, e.db, e.db, e.opts.tables)
	if err != nil {
		return err
	}
	written, err := e.installWritten(ctx, p, dumps)
	if err != nil {
		return err
	}
	rep := &ProofError{}
	differs := func(object, a, b string) error {
		d, err := compareDDL(ctx, k, object, a, b)
		if d != nil {
			rep.Diffs = append(rep.Diffs, *d)
		}

		return err
	}
	for _, d := range dumps {
		for _, name := range slices.Sorted(maps.Keys(d.changed)) {
			obj := d.Module + "/" + name
			if !d.ran[name] {
				if err := differs(obj, history[name], written[name]); err != nil {
					return err
				}
			}
			entry, err := e.lockDDL(ctx, k, d.Lock.Objects[name].DDL)
			if err != nil {
				return fmt.Errorf("schema.lock of %s: %w", obj, err)
			}
			if err := differs(obj+" (schema.lock)", history[name], entry); err != nil {
				return err
			}
		}
	}
	if len(rep.Diffs) > 0 {
		return rep
	}

	return nil
}

// installWritten installs the modules of dumps, with their schema/ and schema.lock as
// the dumps write them, into a second scratch database and returns its canonical DDL
// formatted by e's server; none when every changed file is a schema file the install
// ran.
func (e *Engine) installWritten(ctx context.Context, p *Project, dumps []*Dump) (map[string]string, error) {
	if !slices.ContainsFunc(dumps, func(d *Dump) bool {
		for name := range d.changed {
			if !d.ran[name] {
				return true
			}
		}

		return false
	}) {
		return map[string]string{}, nil
	}
	if e.opts.scratch == nil {
		return nil, ErrNoScratch
	}
	fsys, err := writtenFS(e.fsys, p, dumps)
	if err != nil {
		return nil, err
	}
	db, drop, err := e.opts.scratch(ctx)
	if err != nil {
		return nil, err
	}
	modules := make([]string, len(dumps))
	for i, d := range dumps {
		modules[i] = d.Module
	}
	proof := &Engine{db: db, fsys: fsys, opts: e.opts}
	if err := proof.InstallScratch(ctx, Modules(modules...)); err != nil {
		return nil, errors.Join(fmt.Errorf("install of the written schema: %w", err), drop())
	}
	written, err := canonicalDDL(ctx, db, e.db, e.opts.tables)

	return written, errors.Join(err, drop())
}

// writtenFS is fsys with schema/ and schema.lock of the modules of dumps as the dumps
// write them.
func writtenFS(fsys fs.FS, p *Project, dumps []*Dump) (fstest.MapFS, error) {
	out := fstest.MapFS{}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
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
		schema := path.Join(dir, "schema") + "/"
		for name := range out {
			if strings.HasPrefix(name, schema) && path.Ext(name) == ".sql" {
				delete(out, name)
			}
		}
		for _, f := range d.Files {
			out[schema+f.Path] = &fstest.MapFile{Data: f.Content}
		}
		out[path.Join(dir, loader.LockFile)] = &fstest.MapFile{Data: d.Lock.Marshal()}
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
	if e.opts.topology.IsCluster() {
		on = " ON CLUSTER " + sqlfile.QuoteString(e.opts.topology.Cluster)
	}
	settings, err := state.DDLSettings(e.opts.topology.IsCluster(), e.opts.topology.Settings)
	if err != nil {
		return err
	}

	return ddl.DropInOrder(ctx, e.db, drops, on, settings) //nolint:wrapcheck // names the object
}
