package engine

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/runner"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// Install applies the selected modules (docs/spec/CLI.md, "install"): validation,
// mode detection with the unmanaged-schema guard or auto-adopt, then per module
// bootstrap or pending migrations. The plan is computed
// without the lock; when it is not empty the lock is taken and the plan recomputed,
// so a run that waited for another one usually finds nothing left to do.
//
// The returned plan is the one executed (with DryRun: the one that would be).
func (e *Engine) Install(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, validated)
	if err != nil {
		return nil, err
	}

	return r.executeVerified(ctx, r.planInstall)
}

// Adopt takes over a database whose schema matches schema/ (docs/spec/CLI.md,
// "adopt"): preconditions, existence of every schema object, then the migrations are
// recorded. Schema objects are not touched.
func (e *Engine) Adopt(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, validated)
	if err != nil {
		return nil, err
	}

	return r.executeVerified(ctx, func(ctx context.Context) (*Plan, error) {
		snap, err := r.snapshot(ctx)
		if err != nil {
			return nil, err
		}

		return r.planAdopt(ctx, snap)
	})
}

// executeVerified is execute followed by the verification (docs/spec/CLI.md, install
// step 6); on a verification failure the applied plan is returned with the error. With
// migrations left after the target, missing objects are not checked: those migrations
// may create them.
func (r *run) executeVerified(ctx context.Context, plan func(context.Context) (*Plan, error)) (*Plan, error) {
	p, err := r.execute(ctx, plan)
	if err != nil {
		return nil, err
	}
	partly := p.AfterTarget() > 0
	p.PartlyVerified = partly && !r.ro.noVerify && !r.ro.dryRun

	return p, r.autoVerify(ctx, partly)
}

// execute plans without the lock, runs the preflight, then plans again and applies
// under the lock. A failed first plan is not final when locking: another run may be
// in the middle of creating the state tables; the preflight then runs under the lock.
func (r *run) execute(ctx context.Context, plan func(context.Context) (*Plan, error)) (*Plan, error) {
	p, err := plan(ctx)
	if r.ro.dryRun || (err == nil && p.Empty()) {
		return p, err
	}
	if err != nil && !r.lockEnabled() {
		return nil, err
	}
	checked := err == nil
	if checked {
		if err := r.preflight(ctx, p.scripts(), r.externals(p)); err != nil {
			return nil, err
		}
	}
	err = r.locked(ctx, func(ctx context.Context) error {
		if p, err = plan(ctx); err != nil || p.Empty() {
			return err
		}
		if !checked {
			if err := r.preflight(ctx, p.scripts(), r.externals(p)); err != nil {
				return err
			}
		}
		if err := r.awaitDDL(ctx); err != nil {
			return err
		}

		return r.apply(ctx, p)
	})
	if err != nil {
		return nil, err
	}

	return p, nil
}

func (r *run) apply(ctx context.Context, p *Plan) error {
	if err := r.st.Ensure(ctx); err != nil {
		return err
	}
	rn := r.runner()
	log := r.e.opts.logger
	own, err := r.owning(ctx)
	if err != nil {
		return err
	}
	for _, mp := range p.Modules {
		if !mp.noop() {
			log.InfoContext(ctx, "module", "module", mp.Name, "action", mp.Action)
		}
		var err error
		switch mp.Action {
		case ActionBootstrap:
			err = r.bootstrap(ctx, rn, mp)
		case ActionMigrate:
			err = r.migrate(ctx, rn, mp)
		case ActionAdopt:
			err = r.adopt(ctx, rn, mp)
		}
		if err != nil {
			return err
		}
		if err := own(mp.Name); err != nil {
			return err
		}
	}

	return r.tail(ctx, rn, p, own)
}

// owning returns own, which gives the objects created since its last call to module
// (Owners); a no-op without Owners.
func (r *run) owning(ctx context.Context) (func(module string) error, error) {
	if r.ro.owners == nil {
		return func(string) error { return nil }, nil
	}
	seen, err := r.objectsSeen(ctx, nil)
	if err != nil {
		return nil, err
	}

	return func(module string) error {
		if seen, err = r.objectsSeen(ctx, seen); err != nil {
			return err
		}
		for n, isNew := range seen {
			if _, ok := r.ro.owners[n]; isNew && !ok {
				r.ro.owners[n] = module
			}
		}

		return nil
	}, nil
}

// tail applies the tail of the plan, then records the bootstrapped modules with schema
// files installed: a run that failed before leaves them not installed, and nothing
// flowing; a re-run creates what is missing and completes them. Then it executes the
// migrations of those modules their schema.lock does not include (planBootstrap), in
// the order of the modules, as the pending migrations of an installed module: a re-run
// after a failure applies the rest as such. What they create is the module's (own).
func (r *run) tail(ctx context.Context, rn *runner.Runner, p *Plan, own func(string) error) error {
	if p.Tail != nil {
		if len(p.Tail.Objects) > 0 {
			r.e.opts.logger.InfoContext(ctx, "tail", "objects", len(p.Tail.Objects))
		}
		// One by one: flows start here, and a failure stops the next ones from starting.
		if err := r.applyFiles(ctx, rn, p.Tail.Objects, 1); err != nil {
			return err
		}
	}
	for _, mp := range p.Modules {
		if mp.Action == ActionBootstrap && mp.hasSchema {
			if err := r.recordModule(ctx, mp.Name, state.Bootstrap); err != nil {
				return err
			}
		}
	}

	return r.deferred(ctx, rn, p, own)
}

// deferred executes the migrations of the bootstrapped modules their schema.lock does
// not include (tail), module by module.
func (r *run) deferred(ctx context.Context, rn *runner.Runner, p *Plan, own func(string) error) error {
	for _, mp := range p.Modules {
		if mp.Action != ActionBootstrap || !mp.hasSchema {
			continue
		}
		if err := r.migrate(ctx, rn, mp.only(StepExecute)); err != nil {
			return err
		}
		if err := own(mp.Name); err != nil {
			return err
		}
	}

	return nil
}

// only returns the plan of the module with only its migrations of step s.
func (m *ModulePlan) only(s Step) *ModulePlan {
	out := &ModulePlan{Name: m.Name}
	for _, mig := range m.Migrations {
		if mig.Step == s {
			out.Migrations = append(out.Migrations, mig)
		}
	}

	return out
}

// parallel is how many schema objects of a level a module's part creates at a time
// (install.parallel): one by one in the scratch installs of schema refresh, whose
// references are those refresh is about to check.
func (r *run) parallel() int {
	if r.ro.oneByOne {
		return 1
	}

	return r.e.opts.parallel
}

// applyFiles executes the schema files of a group of objects, skipped ones left out: in
// plan order when parallel is 1; otherwise level by level of the group, the files of a
// level at most parallel at a time (docs/DESIGN.md, "Order"). A level starts when every
// file of the level before it is done; when files of a level fail, the others of the
// level are finished and their errors returned in plan order.
func (r *run) applyFiles(ctx context.Context, rn *runner.Runner, files []*FilePlan, parallel int) error {
	if parallel <= 1 {
		for _, f := range files {
			if err := r.applyFile(ctx, rn, f); err != nil {
				return err
			}
			r.applied(f)
		}

		return nil
	}
	for _, level := range byLevel(files) {
		if err := r.applyLevel(ctx, rn, level, parallel); err != nil {
			return err
		}
	}

	return nil
}

// applyLevel executes the files of one level, at most parallel at a time.
func (r *run) applyLevel(ctx context.Context, rn *runner.Runner, files []*FilePlan, parallel int) error {
	errs := make([]error, len(files))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, f := range files {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			errs[i] = r.applyFile(ctx, rn, f)
		})
	}
	wg.Wait()
	for i, f := range files {
		if errs[i] == nil {
			r.applied(f)
		}
	}

	return errors.Join(errs...)
}

// applyFile executes the schema file of an object unless it is skipped.
func (r *run) applyFile(ctx context.Context, rn *runner.Runner, f *FilePlan) error {
	log := r.e.opts.logger
	if f.Skipped {
		log.InfoContext(ctx, "schema object", "module", f.Module, "object", f.Object, "outcome", "skipped")

		return nil
	}
	log.DebugContext(ctx, "schema object", "module", f.Module, "object", f.Object, "class", f.Class,
		"outcome", "applying")
	if err := rn.Exec(ctx, runner.Script{Name: f.Path, SQL: f.SQL, Source: f.Source}); err != nil {
		return err
	}
	log.InfoContext(ctx, "schema object", "module", f.Module, "object", f.Object, "class", f.Class,
		"outcome", "applied")

	return nil
}

// applied records an executed schema file in the history of the run, in plan order.
func (r *run) applied(f *FilePlan) {
	if !f.Skipped {
		r.ran(sqlfile.Script{Module: f.Module, Path: f.Path, Raw: f.Source, Schema: true})
	}
}

// byLevel splits the files of a group by level, in plan order within a level.
func byLevel(files []*FilePlan) [][]*FilePlan {
	var out [][]*FilePlan
	for _, f := range files {
		for len(out) < max(f.level, 1) {
			out = append(out, nil)
		}
		i := max(f.level, 1) - 1
		out[i] = append(out[i], f)
	}

	return slices.DeleteFunc(out, func(l []*FilePlan) bool { return len(l) == 0 })
}

// ran records an executed script in the history of the run (History).
func (r *run) ran(s sqlfile.Script) {
	if r.ro.history != nil {
		*r.ro.history = append(*r.ro.history, s)
	}
}

// objectsSeen lists the objects of the database for Owners: true for the objects not in
// prev (none when prev is nil).
func (r *run) objectsSeen(ctx context.Context, prev map[string]bool) (map[string]bool, error) {
	tables, err := ddl.Tables(ctx, r.e.db)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(tables))
	for _, t := range tables {
		_, old := prev[t.Name]
		out[t.Name] = prev != nil && !old
	}

	return out, nil
}

// bootstrap applies the part of a module before the tail: its schema objects and the
// migrations they reflect, recorded (version 0, installed, and the later migrations
// after the tail); or for a module without schema files version 0 and its migrations
// executed.
func (r *run) bootstrap(ctx context.Context, rn *runner.Runner, mp *ModulePlan) error {
	if mp.hasSchema {
		if err := r.applyFiles(ctx, rn, mp.Schema, r.parallel()); err != nil {
			return err
		}

		return r.recordMigrations(ctx, mp.only(StepRecord), state.Bootstrap)
	}
	if err := r.recordModule(ctx, mp.Name, state.Bootstrap); err != nil {
		return err
	}

	return r.migrate(ctx, rn, mp)
}

func (r *run) migrate(ctx context.Context, rn *runner.Runner, mp *ModulePlan) error {
	for _, m := range mp.Migrations {
		apply := func(ctx context.Context) error { return rn.Up(ctx, m.toRun(mp.Name), state.Executed) }
		if around := r.ro.aroundMigration; around != nil {
			if err := around(ctx, mp.Name, m.Version, apply); err != nil {
				return err
			}
		} else if err := apply(ctx); err != nil {
			return err
		}
		r.ran(sqlfile.Script{Module: mp.Name, Path: m.Path, Raw: m.Source})
		r.e.opts.logger.InfoContext(ctx, "migration", "module", mp.Name, "file", m.Path, "outcome", "applied")
	}

	return nil
}

func (m *MigrationPlan) toRun(module string) runner.Migration {
	return runner.Migration{
		Module: module, Version: m.Version, File: path.Base(m.Path), Path: m.Path,
		Content: m.Source, Checksum: m.checksum, SQL: m.SQL,
	}
}

// adopt records the migrations of an adopted module that are done, executes the
// others, then records version 0. A module with executed migrations is first compared
// with schema.lock (planAdopt): on a difference it stays not installed, and the next
// run compares it again.
func (r *run) adopt(ctx context.Context, rn *runner.Runner, mp *ModulePlan) error {
	if err := r.recordMigrations(ctx, mp.only(StepRecord), state.Adopt); err != nil {
		return err
	}
	if err := r.migrate(ctx, rn, mp.only(StepExecute)); err != nil {
		return err
	}
	if mp.checkAfter {
		if err := r.adoptable(ctx, []string{mp.Name}); err != nil {
			return err
		}
	}

	return r.recordModule(ctx, mp.Name, state.Adopt)
}

// recordModule writes the event of a module as a whole: version 0
// (docs/spec/STATE_TABLES.md).
func (r *run) recordModule(ctx context.Context, module string, action state.Action) error {
	return r.st.Record(ctx, state.Event{Module: module, Version: 0, Action: action})
}

// recordMigrations writes events of the given action for the planned migrations.
func (r *run) recordMigrations(ctx context.Context, mp *ModulePlan, action state.Action) error {
	events := make([]state.Event, 0, len(mp.Migrations))
	for _, m := range mp.Migrations {
		events = append(events, state.Event{
			Module: mp.Name, Version: m.Version, Action: action, File: path.Base(m.Path), Checksum: m.checksum,
			Content: m.Source, Alias: strings.Join(m.Aliases, " "),
		})
	}
	if err := r.st.Record(ctx, events...); err != nil {
		return err
	}
	for _, m := range mp.Migrations {
		r.e.opts.logger.InfoContext(ctx, "migration", "module", mp.Name, "file", m.Path, "outcome", "recorded")
	}

	return nil
}
