package modhouse

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// Plan returns what Install would do. It is read-only and never locks.
func (e *Engine) Plan(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, true)
	if err != nil {
		return nil, err
	}

	return r.planInstall(ctx)
}

// PlanAdopt returns what Adopt would do, including the precondition checks.
func (e *Engine) PlanAdopt(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, true)
	if err != nil {
		return nil, err
	}
	snap, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}

	return r.planAdopt(ctx, snap, r.applyRepeatables())
}

func (r *run) applyRepeatables() bool {
	if r.ro.applyRepeatables != nil {
		return *r.ro.applyRepeatables
	}

	return r.e.opts.adopt.ApplyRepeatables
}

// planInstall plans Install (CLI.md, "install"): mode detection, unmanaged-schema
// guard or auto-adopt, then per module bootstrap or pending migrations, then changed
// repeatables.
func (r *run) planInstall(ctx context.Context) (*Plan, error) {
	snap, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if snap.mode == ModeFresh {
		existing, _, err := r.existingObjects(ctx)
		if err != nil {
			return nil, err
		}
		if len(existing) > 0 {
			if r.e.opts.adopt.Auto {
				r.e.opts.logger.InfoContext(ctx, "no modhouse state but the schema exists: auto-adopt")

				return r.planAdopt(ctx, snap, r.e.opts.adopt.ApplyRepeatables)
			}

			return nil, &UnmanagedSchemaError{Objects: flatten(r.order, existing)}
		}
	}

	plan := &Plan{Mode: snap.mode}
	var (
		edited     []string
		outOfOrder []OutOfOrderMigration
	)
	for _, name := range r.order {
		m := r.p.Module(name)
		ms := snap.journal.Module(name)
		mp := &ModulePlan{Name: name, Installed: ms.Installed()}
		if mp.Installed {
			mp.Action = ActionMigrate
			ed, ooo, err := r.pending(m, ms, mp)
			if err != nil {
				return nil, err
			}
			edited = append(edited, ed...)
			outOfOrder = append(outOfOrder, ooo...)
		} else if err := r.planBootstrap(m, ms, mp); err != nil {
			return nil, err
		} else if r.ro.explain {
			mp.Objects = r.explain(m)
		}
		if mp.Repeatables, err = r.planRepeatables(m, snap, StepExecute); err != nil {
			return nil, err
		}
		plan.Modules = append(plan.Modules, mp)
	}

	var errs []error
	if len(edited) > 0 {
		errs = append(errs, &EditedMigrationError{Paths: edited})
	}
	if len(outOfOrder) > 0 && !r.ro.allowOutOfOrder {
		errs = append(errs, &OutOfOrderError{Migrations: outOfOrder})
	}

	return plan, errors.Join(errs...)
}

// planBootstrap plans a module that is not installed: schema phases, then migrations
// recorded (module with schema files) or executed (migration-only module). Versions
// already applied by an interrupted bootstrap are not recorded again.
func (r *run) planBootstrap(m *Module, ms *state.ModuleState, mp *ModulePlan) error {
	mp.Action = ActionBootstrap
	var err error
	if mp.Schema, err = r.planSchema(m); err != nil {
		return err
	}
	step := StepRecord
	if len(m.SchemaFiles()) == 0 {
		step = StepExecute
	}
	for _, mig := range m.Migrations {
		if _, ok := ms.Applied(mig.Version); ok && step == StepRecord {
			continue
		}
		mpl, err := r.migrationPlan(mig, step)
		if err != nil {
			return err
		}
		mp.Migrations = append(mp.Migrations, mpl)
	}

	return nil
}

// pending plans the pending migrations of an installed module and reports edited and
// out-of-order migrations.
func (r *run) pending(m *Module, ms *state.ModuleState, mp *ModulePlan) ([]string, []OutOfOrderMigration, error) {
	var (
		edited     []string
		outOfOrder []OutOfOrderMigration
	)
	latest := ms.MaxApplied()
	for _, mig := range m.Migrations {
		if e, ok := ms.Applied(mig.Version); ok {
			if e.Checksum != "" && e.Checksum != sqlfile.Checksum(mig.Content) {
				edited = append(edited, mig.Path)
			}

			continue
		}
		if mig.Version < latest {
			outOfOrder = append(outOfOrder, OutOfOrderMigration{Module: m.Name, Path: mig.Path, Latest: latest})
		}
		mpl, err := r.migrationPlan(mig, StepExecute)
		if err != nil {
			return nil, nil, err
		}
		mp.Migrations = append(mp.Migrations, mpl)
	}

	return edited, outOfOrder, nil
}

func (r *run) migrationPlan(mig *Migration, step Step) (*MigrationPlan, error) {
	mp := &MigrationPlan{
		Version: mig.Version, Path: mig.Path, Step: step,
		content: string(mig.Content), checksum: sqlfile.Checksum(mig.Content),
	}
	if step == StepExecute {
		var err error
		if mp.SQL, err = r.prepare(&mig.File); err != nil {
			return nil, err
		}
	}

	return mp, nil
}

func (r *run) planSchema(m *Module) ([]*PhasePlan, error) {
	var out []*PhasePlan
	for _, d := range m.Phases {
		if !d.Valid || len(d.Files) == 0 {
			continue
		}
		pp := &PhasePlan{Phase: d.Phase, Dir: d.Path, Skipped: r.skipped(d.Phase)}
		for _, f := range d.Files {
			fp := &FilePlan{Path: f.Path}
			if !pp.Skipped {
				var err error
				if fp.SQL, err = r.prepare(f); err != nil {
					return nil, err
				}
			}
			pp.Files = append(pp.Files, fp)
		}
		out = append(out, pp)
	}

	return out, nil
}

// planRepeatables lists the repeatables whose checksum differs from the recorded one.
func (r *run) planRepeatables(m *Module, snap *snapshot, step Step) ([]*RepeatablePlan, error) {
	var out []*RepeatablePlan
	for _, f := range m.Repeatables {
		sum := sqlfile.Checksum(f.Content)
		if snap.repeatables[state.RepeatableKey{Module: m.Name, Name: f.Name()}] == sum {
			continue
		}
		rp := &RepeatablePlan{Name: f.Name(), Path: f.Path, Step: step, checksum: sum}
		if step == StepExecute {
			var err error
			if rp.SQL, err = r.prepare(f); err != nil {
				return nil, err
			}
		}
		out = append(out, rp)
	}

	return out, nil
}

// planAdopt plans Adopt (CLI.md, "adopt"): selected modules must not be installed and
// must have schema/ (an empty module is adopted with nothing to compare), preconditions
// must hold and every schema object must exist.
func (r *run) planAdopt(ctx context.Context, snap *snapshot, applyRepeatables bool) (*Plan, error) {
	var bad NotAdoptableError
	for _, name := range r.order {
		switch {
		case snap.journal.Module(name).Installed():
			bad.Installed = append(bad.Installed, name)
		case len(r.p.Module(name).SQLFiles()) == 0:
		case len(r.p.Module(name).SchemaFiles()) == 0:
			bad.NoSchema = append(bad.NoSchema, name)
		}
	}
	if len(bad.Installed) > 0 || len(bad.NoSchema) > 0 {
		return nil, &bad
	}
	if err := r.checkPreconditions(ctx); err != nil {
		return nil, err
	}
	_, missing, err := r.existingObjects(ctx)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, &MissingObjectsError{Objects: flatten(r.order, missing)}
	}
	if err := r.checkLocks(ctx); err != nil {
		return nil, err
	}

	step := StepRecord
	if applyRepeatables {
		step = StepExecute
	}
	plan := &Plan{Mode: snap.mode, Adopt: true}
	for _, name := range r.order {
		m := r.p.Module(name)
		mp := &ModulePlan{Name: name, Action: ActionAdopt}
		for _, mig := range m.Migrations {
			mpl, err := r.migrationPlan(mig, StepRecord)
			if err != nil {
				return nil, err
			}
			mp.Migrations = append(mp.Migrations, mpl)
		}
		if mp.Repeatables, err = r.planRepeatables(m, snap, step); err != nil {
			return nil, err
		}
		plan.Modules = append(plan.Modules, mp)
	}

	return plan, nil
}

// checkPreconditions runs the adopt preconditions; each must return true or 1.
func (r *run) checkPreconditions(ctx context.Context) error {
	for _, p := range r.e.opts.adopt.Preconditions {
		var v string
		if err := r.e.db.QueryRowContext(ctx, p.Query).Scan(&v); err != nil {
			return fmt.Errorf("adopt precondition %q: %w", p.Name, err)
		}
		if v != "1" && v != "true" {
			return &PreconditionError{Name: p.Name}
		}
		r.e.opts.logger.InfoContext(ctx, "adopt precondition holds", "precondition", p.Name)
	}

	return nil
}

// flatten lists module/object in module order.
func flatten(order []string, objects map[string][]string) []string {
	var out []string
	for _, m := range order {
		for _, o := range objects[m] {
			out = append(out, m+"/"+o)
		}
	}

	return slices.Clip(out)
}
