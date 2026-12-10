package engine

import (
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
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

var errProofMissingObject = errcode.New("unexpected", "proof: object missing")

// proofDifference qualifies catalog differences for both generation sources.
func proofDifference(p *Project, dumps []*Dump, diff *DiffReport) error {
	if diff.OK() && len(diff.Unverified) == 0 {
		return nil
	}
	rep := &ProofError{Edited: map[string]string{}}
	objects := make(map[string]string)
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
	rep.add(diff, objects)
	if !rep.empty() {
		return rep
	}
	return fmt.Errorf("%w %s", errUnverifiedCatalog, strings.Join(diff.Unverified, ", "))
}

// installStaged runs the lock-based restore plan and compares the installed
// catalog with the source snapshot. The caller interprets the report and can
// verify additional facts on the same installation before scratch cleanup.
// Neither this helper nor its callback publishes files.
func (e *Engine) installStaged(ctx context.Context, fsys fs.FS, dumps []*Dump, snapshot map[string]string,
	before func(*Engine) error, fn func(*Engine, *Plan, *DiffReport) error,
) error {
	if e.opts.scratch == nil {
		return ErrNoScratch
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
	tables, err := ddl.Tables(ctx, db)
	if err != nil {
		return errors.Join(err, drop())
	}
	if len(tables) != 0 {
		return errors.Join(ErrDatabaseNotEmpty, drop())
	}
	proof, err = proof.ForScratch(ctx)
	if err != nil {
		return errors.Join(err, drop())
	}
	if before != nil {
		if err := before(proof); err != nil {
			return errors.Join(err, drop())
		}
	}
	if err := proof.checkHistorySettings(ctx); err != nil {
		return errors.Join(err, drop())
	}
	plan, err := proof.restoreCatalog(ctx, modules)
	if err != nil {
		return errors.Join(fmt.Errorf("install of the written schema: %w", err), drop())
	}

	report, err := diffFrom(ctx, e.db, proof.db, snapshot)
	if err != nil {
		return errors.Join(err, drop())
	}

	return errors.Join(fn(proof, plan, report), drop())
}

// restoreCatalog shares the schema planner and executor with Install, but
// a complete candidate does not need a migration plan or a state journal.
// Partial native refresh still needs its unrefreshed dependencies prepared.
func (e *Engine) restoreCatalog(ctx context.Context, modules []string) (*Plan, error) {
	r, err := e.begin(ctx, []RunOption{Modules(modules...), NoVerify(), NoLock(), oneByOne(), checkSource()}, validated)
	if err != nil {
		return nil, err
	}
	for _, name := range r.order {
		if !slices.Contains(modules, name) {
			return r.executeVerified(ctx, r.planInstall)
		}
	}

	return r.restoreSchemaObjects(ctx)
}

// restoreSchemaObjects is used only in a fresh, isolated proof database.
// Its plan contains schema files, including the streaming tail, and no migrations.
func (r *run) restoreSchemaObjects(ctx context.Context) (*Plan, error) {
	plan := &Plan{Mode: ModeFresh, Tail: &TailPlan{}}
	for _, name := range r.order {
		plan.Modules = append(plan.Modules, &ModulePlan{Name: name, Action: ActionBootstrap})
	}
	if err := r.planObjects(plan, r.order); err != nil {
		return nil, err
	}
	scripts := plan.scripts()
	if err := r.preflightWithRequirements(ctx, scripts, r.externals(plan), r.schemaRequirements(scripts)); err != nil {
		return nil, err
	}
	if err := r.awaitDDL(ctx); err != nil {
		return nil, err
	}
	rn := r.runner()
	for _, mp := range plan.Modules {
		if err := r.applyFiles(ctx, rn, mp.Schema, 1); err != nil {
			return nil, err
		}
	}
	if err := r.applyFiles(ctx, rn, plan.Tail.Objects, 1); err != nil {
		return nil, err
	}

	return plan, nil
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
