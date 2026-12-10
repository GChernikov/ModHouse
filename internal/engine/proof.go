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
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

var errProofMissingObject = errcode.New("unexpected", "proof: object missing")

// proveWritten proves the dumps (docs/DESIGN.md, "Schema refresh"): the modules, with
// their schema/ and schema.lock as the dumps write them, are installed into a second
// scratch database, and every managed object there is compared with the object of
// e's database (the history), including unrefreshed dependencies;
// the lock entry of every object not kept verbatim, its placeholders expanded, is
// compared with the history too. A file kept verbatim that does not reproduce the
// history was edited without a migration (ProofError.Edited).
func (e *Engine) proveWritten(ctx context.Context, p *Project, dumps []*Dump, facts *dumpFacts) (*Plan, error) {
	k := facts.k
	history, err := facts.canonicalSchema(ctx)
	if err != nil {
		return nil, err
	}
	rep := &ProofError{Edited: map[string]string{}}
	objects := make(map[string]string) // object → module/object
	for _, m := range p.Modules {
		for name := range schemaObjects(m) {
			objects[name] = m.Name + "/" + name
		}
	}
	for _, d := range dumps {
		dir := path.Join(p.Module(d.Module).Dir, project.SchemaDir)
		for _, f := range d.Files {
			objects[f.Object] = d.Module + "/" + f.Object
			if f.Verbatim {
				rep.Edited[d.Module+"/"+f.Object] = path.Join(dir, f.Path)
			}
		}
	}
	plan, err := e.installWritten(ctx, p, dumps, func(written *sql.DB) error {
		diff, err := diffFrom(ctx, e.db, written, history)
		if err != nil {
			return err
		}
		rep.add(diff, objects)

		return nil
	})
	if err != nil {
		return nil, err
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
				return nil, fmt.Errorf("schema.lock of %s: %w", obj, err)
			}
			live, ok := history[name]
			if !ok {
				return nil, fmt.Errorf("%w from the history database: schema.lock of %s", errProofMissingObject, obj)
			}
			if diff, err := compareDDL(ctx, k, obj+" (schema.lock)", live, entry); err != nil {
				return nil, err
			} else if diff != nil {
				rep.Diffs = append(rep.Diffs, *diff)
			}
		}
	}
	if !rep.empty() {
		return nil, rep
	}

	return plan, nil
}

// installWritten installs the modules of dumps, with their schema/ and schema.lock as
// the dumps write them, into a second scratch database, calls fn with it and drops it.
// Unlike the history install, it uses the new locks (the real fresh-install path).
// Its executed plan also supplies the reverse order proof.
func (e *Engine) installWritten(ctx context.Context, p *Project, dumps []*Dump, fn func(*sql.DB) error) (*Plan, error) {
	if e.opts.scratch == nil {
		return nil, ErrNoScratch
	}
	fsys, err := writtenFS(e.fsys, p, dumps)
	if err != nil {
		return nil, err
	}
	return e.installStaged(ctx, fsys, dumps, nil, func(proof *Engine, _ *Plan) error {
		return fn(proof.db)
	})
}

// installStaged runs the actual lock-based plan and permits verification of
// that exact plan and its database before scratch cleanup. The caller stages
// the project once; neither this helper nor its callback publishes files.
func (e *Engine) installStaged(ctx context.Context, fsys fs.FS, dumps []*Dump, before func(*Engine) error, fn func(*Engine, *Plan) error) (*Plan, error) {
	if e.opts.scratch == nil {
		return nil, ErrNoScratch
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
	tables, err := ddl.Tables(ctx, db)
	if err != nil {
		return nil, errors.Join(err, drop())
	}
	if len(tables) != 0 {
		return nil, errors.Join(ErrDatabaseNotEmpty, drop())
	}
	proof, err = proof.ForScratch(ctx)
	if err != nil {
		return nil, errors.Join(err, drop())
	}
	if before != nil {
		if err := before(proof); err != nil {
			return nil, errors.Join(err, drop())
		}
	}
	if err := proof.checkHistorySettings(ctx); err != nil {
		return nil, errors.Join(err, drop())
	}
	plan, err := proof.Install(ctx, Modules(modules...), NoVerify(), NoLock(), oneByOne(), checkSource())
	if err != nil {
		return nil, errors.Join(fmt.Errorf("install of the written schema: %w", err), drop())
	}

	return plan, errors.Join(fn(proof, plan), drop())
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

// proofFiles returns the schema files in the executed bootstrap order.
func proofFiles(plan *Plan) []*FilePlan {
	var files []*FilePlan
	for _, mp := range plan.Modules {
		files = append(files, mp.Schema...)
	}
	if plan.Tail != nil {
		files = append(files, plan.Tail.Objects...)
	}
	return files
}

// proofDrops projects the executed fresh-install plan onto refreshed objects.
// All planned schema objects, including dependency modules, participate in the
// order check; only refreshed objects are dropped from the history database.
func proofDrops(plan *Plan, dumps []*Dump) ([]ddl.Dropped, error) {
	type entry struct {
		module string
		lock   project.LockObject
	}
	selected := make(map[string]entry)
	for _, d := range dumps {
		for name, lo := range d.Lock.Objects {
			if _, ok := selected[name]; ok {
				return nil, fmt.Errorf("%w: duplicate object %s/%s", ErrReferenceCycle, d.Module, name)
			}
			selected[name] = entry{d.Module, lo}
		}
	}
	files := proofFiles(plan)
	rank := make(map[string]int, len(files))
	for i, f := range files {
		if !f.Skipped {
			rank[f.Object] = i
		}
	}
	var drops []ddl.Dropped
	for _, f := range files {
		e, ok := selected[f.Object]
		if !ok || f.Skipped || f.Module != e.module {
			continue
		}
		for _, to := range slices.Sorted(maps.Keys(e.lock.After)) {
			if j, ok := rank[to]; ok && j >= rank[f.Object] {
				return nil, fmt.Errorf("%w: %s/%s references %s, which is not earlier in install order",
					ErrReferenceCycle, f.Module, f.Object, to)
			}
		}
		drops = append(drops, ddl.Dropped{Name: f.Object, Kind: e.lock.Kind})
		delete(selected, f.Object)
	}
	if len(selected) > 0 {
		return nil, fmt.Errorf("%w from the install plan: %s", errProofMissingObject,
			strings.Join(slices.Sorted(maps.Keys(selected)), ", "))
	}
	slices.Reverse(drops)
	return drops, nil
}

// proveOrder drops the refreshed objects in reverse of the actual executed
// fresh-install plan, with server-side referential dependency checks.
func (e *Engine) proveOrder(ctx context.Context, plan *Plan, dumps []*Dump) error {
	drops, err := proofDrops(plan, dumps)
	if err != nil {
		return err
	}
	on := ""
	if c := e.opts.topology.OnCluster(); c != "" {
		on = " ON CLUSTER " + sqlfile.QuoteString(c)
	}
	return ddl.DropInOrder(ctx, e.db, drops, on, e.opts.ddlSettings) //nolint:wrapcheck // names the object
}
