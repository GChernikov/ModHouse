package modhouse

import (
	"context"
	"path"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/goose"
	"github.com/gchernikov/modhouse/internal/state"
)

// Install applies the selected modules (docs/spec/CLI.md, "install"): validation,
// mode detection with the unmanaged-schema guard or auto-adopt, then per module
// bootstrap or pending migrations, then changed repeatables. The plan is computed
// without the lock; when it is not empty the lock is taken and the plan recomputed,
// so a run that waited for another one usually finds nothing left to do.
//
// The returned plan is the one executed (with DryRun: the one that would be).
func (e *Engine) Install(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, true)
	if err != nil {
		return nil, err
	}

	return r.executeVerified(ctx, r.planInstall)
}

// Adopt takes over a database whose schema matches schema/ (docs/spec/CLI.md,
// "adopt"): preconditions, existence of every schema object, then the migrations are
// recorded and the repeatables recorded (or executed with ApplyRepeatables). Schema
// objects are not touched.
func (e *Engine) Adopt(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, true)
	if err != nil {
		return nil, err
	}

	return r.executeVerified(ctx, func(ctx context.Context) (*Plan, error) {
		snap, err := r.snapshot(ctx)
		if err != nil {
			return nil, err
		}

		return r.planAdopt(ctx, snap, r.applyRepeatables())
	})
}

// executeVerified is execute followed by the verification (docs/spec/CLI.md, install
// step 7); on a verification failure the applied plan is returned with the error.
func (r *run) executeVerified(ctx context.Context, plan func(context.Context) (*Plan, error)) (*Plan, error) {
	p, err := r.execute(ctx, plan)
	if err != nil {
		return nil, err
	}

	return p, r.autoVerify(ctx)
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
	runner := r.runner()
	log := r.e.opts.logger
	var seen map[string]bool
	if r.ro.owners != nil {
		var err error
		if seen, err = r.objectsSeen(ctx, nil); err != nil {
			return err
		}
	}
	for _, mp := range p.Modules {
		if mp.Action != ActionMigrate || len(mp.Migrations) > 0 || len(mp.Repeatables) > 0 {
			log.InfoContext(ctx, "module", "module", mp.Name, "action", mp.Action)
		}
		var err error
		switch mp.Action {
		case ActionBootstrap:
			err = r.bootstrap(ctx, runner, mp)
		case ActionMigrate:
			err = r.migrate(ctx, runner, mp)
		case ActionAdopt:
			err = r.record(ctx, mp, state.Adopt)
		}
		if err != nil {
			return err
		}
		if err := r.repeatables(ctx, runner, mp); err != nil {
			return err
		}
		if r.ro.owners == nil {
			continue
		}
		if seen, err = r.objectsSeen(ctx, seen); err != nil {
			return err
		}
		for n, isNew := range seen {
			if _, ok := r.ro.owners[n]; isNew && !ok {
				r.ro.owners[n] = mp.Name
			}
		}
	}

	return nil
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

func (r *run) bootstrap(ctx context.Context, runner *goose.Runner, mp *ModulePlan) error {
	log := r.e.opts.logger
	for _, pp := range mp.Schema {
		if pp.Skipped {
			log.InfoContext(ctx, "schema phase", "module", mp.Name, "phase", pp.Dir, "outcome", "skipped")

			continue
		}
		log.InfoContext(ctx, "schema phase", "module", mp.Name, "phase", pp.Dir, "files", len(pp.Files))
		for _, f := range pp.Files {
			if err := runner.Exec(ctx, goose.Script{Name: f.Path, SQL: f.SQL}); err != nil {
				return err
			}
			log.InfoContext(ctx, "schema file", "module", mp.Name, "file", f.Path, "outcome", "applied")
		}
	}
	if len(mp.Schema) > 0 {
		// Migrations are reflected by schema/; version 0 last, so an interrupted
		// bootstrap leaves the module not installed.
		return r.record(ctx, mp, state.Bootstrap)
	}
	if err := r.st.Record(ctx, nil, state.Event{Module: mp.Name, Version: 0, Action: state.Bootstrap}); err != nil {
		return err
	}

	return r.migrate(ctx, runner, mp)
}

func (r *run) migrate(ctx context.Context, runner *goose.Runner, mp *ModulePlan) error {
	for _, m := range mp.Migrations {
		if err := runner.Up(ctx, r.gooseMigration(mp.Name, m), state.Executed); err != nil {
			return err
		}
		r.e.opts.logger.InfoContext(ctx, "migration", "module", mp.Name, "file", m.Path, "outcome", "applied")
	}

	return nil
}

func (r *run) gooseMigration(module string, m *MigrationPlan) goose.Migration {
	return goose.Migration{
		Module: module, Version: m.Version, File: path.Base(m.Path), Path: m.Path,
		Content: m.content, Checksum: m.checksum, SQL: m.SQL,
	}
}

// record writes events of the given action for the planned migrations, then version 0.
func (r *run) record(ctx context.Context, mp *ModulePlan, action state.Action) error {
	events := make([]state.Event, 0, len(mp.Migrations))
	for _, m := range mp.Migrations {
		events = append(events, state.Event{
			Module: mp.Name, Version: m.Version, Action: action, File: path.Base(m.Path), Checksum: m.checksum,
			Content: m.content,
		})
	}
	if err := r.st.Record(ctx, nil, events...); err != nil {
		return err
	}
	for _, m := range mp.Migrations {
		r.e.opts.logger.InfoContext(ctx, "migration", "module", mp.Name, "file", m.Path, "outcome", "recorded")
	}

	return r.st.Record(ctx, nil, state.Event{Module: mp.Name, Version: 0, Action: action})
}

func (r *run) repeatables(ctx context.Context, runner *goose.Runner, mp *ModulePlan) error {
	for _, rp := range mp.Repeatables {
		outcome := "recorded"
		if rp.Step == StepExecute {
			if err := runner.Exec(ctx, goose.Script{Name: rp.Path, SQL: rp.SQL}); err != nil {
				return err
			}
			outcome = "applied"
		}
		if err := r.st.RecordRepeatable(ctx, mp.Name, rp.Name, rp.checksum); err != nil {
			return err
		}
		r.e.opts.logger.InfoContext(ctx, "repeatable", "module", mp.Name, "file", rp.Path, "outcome", outcome)
	}

	return nil
}
