package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/rules"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// Plan returns what Install would do. It is read-only and never locks.
func (e *Engine) Plan(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, validated)
	if err != nil {
		return nil, err
	}

	return r.planInstall(ctx)
}

// PlanAdopt returns what Adopt would do, including the precondition checks.
func (e *Engine) PlanAdopt(ctx context.Context, opts ...RunOption) (*Plan, error) {
	r, err := e.begin(ctx, opts, validated)
	if err != nil {
		return nil, err
	}
	snap, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}

	return r.planAdopt(ctx, snap)
}

// planInstall plans Install (CLI.md, "install"): mode detection, unmanaged-schema
// guard or auto-adopt, then per module bootstrap or pending migrations.
func (r *run) planInstall(ctx context.Context) (*Plan, error) {
	snap, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.checkTarget(snap); err != nil {
		return nil, err
	}
	if snap.mode == ModeFresh {
		existing, _, err := r.existingObjects(ctx, r.order)
		if err != nil {
			return nil, err
		}
		if len(existing) > 0 {
			if r.e.opts.adopt.Auto {
				r.e.opts.logger.InfoContext(ctx, "no modhouse state but the schema exists: auto-adopt")

				return r.planAdopt(ctx, snap)
			}

			return nil, &UnmanagedSchemaError{Objects: flatten(r.order, existing)}
		}
	}

	plan := &Plan{Mode: snap.mode, Tail: &TailPlan{}, To: r.ro.to}
	var (
		edited       []string
		outOfOrder   []OutOfOrderMigration
		bootstrapped []string
	)
	for _, name := range r.order {
		m := r.p.Module(name)
		ms := snap.journal.Module(name)
		mp := &ModulePlan{Name: name, Installed: ms.Installed()}
		if mp.Installed {
			mp.Action = ActionMigrate
			ed, ooo, err := r.pending(ctx, m, ms, mp)
			if err != nil {
				return nil, err
			}
			edited = append(edited, ed...)
			outOfOrder = append(outOfOrder, ooo...)
			mp.AppliedWithoutFile = withoutFile(m, ms)
		} else {
			var err error
			if mp, err = r.planNew(ctx, snap, m, ms, mp); err != nil {
				return nil, err
			}
			if mp.Action == ActionBootstrap {
				bootstrapped = append(bootstrapped, name)
			}
		}
		plan.Modules = append(plan.Modules, mp)
	}
	if err := r.checkBootstrap(ctx, snap, plan); err != nil {
		return nil, err
	}
	if err := r.planObjects(plan, bootstrapped); err != nil {
		return nil, err
	}
	if len(plan.Tail.Objects) == 0 {
		plan.Tail = nil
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

// checkTarget refuses a run with To that cannot bring the database to the target
// (docs/spec/CLI.md, "install"): a version no selected module has, a fresh database or a
// module not installed (a bootstrap or an adopt installs the last version, not the
// target), a module already past it (the target and a newer version applied).
func (r *run) checkTarget(snap *snapshot) error {
	to := r.ro.to
	if to == 0 {
		return nil
	}
	var (
		module              string
		installed, notInstd []string
	)
	for _, name := range r.order {
		if snap.journal.Module(name).Installed() {
			installed = append(installed, name)
		} else {
			notInstd = append(notInstd, name)
		}
		if slices.ContainsFunc(r.p.Module(name).Migrations, func(m *Migration) bool { return m.Version == to }) {
			module = name
		}
	}
	switch {
	case module == "":
		return &UnknownTargetError{Version: to}
	case snap.mode == ModeFresh:
		return &TargetError{Version: to, Fresh: true}
	case len(notInstd) > 0:
		return &TargetError{Version: to, NotInstalled: notInstd, Installed: installed}
	}
	ms := snap.journal.Module(module)
	if _, ok := ms.Applied(to); ok && ms.MaxApplied() > to {
		return &TargetError{Version: to, Module: module, Latest: ms.MaxApplied()}
	}

	return nil
}

// checkBootstrap refuses, before any change, to bootstrap a module with schema files
// over objects that already exist and differ from its schema.lock (docs/spec/CLI.md,
// "install"): a bootstrap records the migrations without running them, so a module
// renamed with a new migration would silently miss its change. What an interrupted
// bootstrap created matches the lock, and a fresh database has nothing to compare.
func (r *run) checkBootstrap(ctx context.Context, snap *snapshot, plan *Plan) error {
	if err := r.checkDeferredOrder(plan); err != nil {
		return err
	}
	var modules []string
	for _, mp := range plan.Modules {
		if mp.Action == ActionBootstrap && mp.hasSchema {
			modules = append(modules, mp.Name)
		}
	}
	if len(modules) == 0 || snap.mode == ModeFresh {
		return nil
	}
	existing, _, err := r.existingObjects(ctx, modules)
	if err != nil {
		return err
	}
	only := make(map[string]bool)
	for _, objs := range existing {
		for _, o := range objs {
			only[o] = true
		}
	}
	if len(only) == 0 {
		return nil
	}
	err = r.checkLocks(ctx, modules, only)
	var lockErr *SchemaLockError
	if !errors.As(err, &lockErr) {
		return err
	}
	out := &BootstrapOverError{Lock: lockErr}
	for _, name := range snap.journal.Modules() {
		if r.p.Module(name) == nil && snap.journal.Module(name).Installed() {
			out.Unknown = append(out.Unknown, name)
		}
	}

	return out
}

// checkDeferredOrder refuses to run migrations of a dependent module before
// the deferred bootstrap migrations of its dependency. Schema/ still needs
// to describe a usable initial schema; this is not general deferred refresh.
func (r *run) checkDeferredOrder(plan *Plan) error {
	deferred := make(map[string]string)
	for _, mp := range plan.Modules {
		var root string
		for _, dep := range r.p.Module(mp.Name).DependsOn {
			if root = deferred[dep]; root != "" {
				break
			}
		}
		executes := slices.ContainsFunc(mp.Migrations, func(m *MigrationPlan) bool { return m.Step == StepExecute })
		if root != "" && !mp.MigrationsAfterTail() && executes {
			return fmt.Errorf("module %s would execute migrations before dependency %s: %w",
				mp.Name, root, &SchemaLockError{Stale: staleLockMigrations(r.p.Module(root))})
		}
		if mp.MigrationsAfterTail() && executes {
			root = mp.Name
		}
		if root != "" {
			deferred[mp.Name] = root
		}
	}

	return nil
}

// planNew plans a module that is not installed: the rest of an adopt (resumeAdopt) or
// a bootstrap.
func (r *run) planNew(ctx context.Context, snap *snapshot, m *Module, ms *state.ModuleState, mp *ModulePlan,
) (*ModulePlan, error) {
	adopted, err := r.resumeAdopt(ctx, snap, m, ms)
	if err != nil || adopted != nil {
		return adopted, err
	}

	return mp, r.planBootstrap(m, ms, mp)
}

// planBootstrap plans a module that is not installed: migrations recorded (module with
// schema files; its objects are planned by planObjects) or executed (migration-only
// module). A module with schema files records only the migrations its schema.lock
// includes: its schema files do not reflect a later one (schema refresh not run), which
// is executed once the module is installed (run.tail), as on a database that has the
// module. Versions already applied by an interrupted bootstrap are not recorded again.
func (r *run) planBootstrap(m *Module, ms *state.ModuleState, mp *ModulePlan) error {
	mp.Action = ActionBootstrap
	mp.hasSchema = len(m.Schema) > 0
	for _, mig := range m.Migrations {
		step := bootstrapStep(m, mig)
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

// bootstrapStep is also used by refresh to validate the migrations that a
// scratch bootstrap actually executes.
func bootstrapStep(m *Module, mig *Migration) Step {
	if len(m.Schema) == 0 || m.Lock != nil && mig.Version > m.Lock.Migration {
		return StepExecute
	}

	return StepRecord
}

// pending plans the pending migrations of an installed module and reports edited and
// out-of-order migrations. With To, the pending ones after it are only counted: they do
// not run, so they are not out of order either.
func (r *run) pending(ctx context.Context, m *Module, ms *state.ModuleState, mp *ModulePlan,
) ([]string, []OutOfOrderMigration, error) {
	var (
		edited     []string
		outOfOrder []OutOfOrderMigration
	)
	latest := ms.MaxApplied()
	for _, mig := range m.Migrations {
		if e, ok := ms.Applied(mig.Version); ok {
			ed, err := r.edited(ctx, m.Name, e, mig)
			if err != nil {
				return nil, nil, err
			}
			if ed {
				edited = append(edited, mig.Path)
			}

			continue
		}
		if r.ro.to > 0 && mig.Version > r.ro.to {
			mp.AfterTarget++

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

// edited reports whether the file of an applied migration changed since it was applied
// (event e). A cosmetic edit is not a change: when the checksum differs, the statements
// of Up and Down are compared token by token with the content of the journal, and the
// annotations (sqlfile.SameStatements). Without content to compare, any change counts.
func (r *run) edited(ctx context.Context, module string, e state.Event, mig *Migration) (bool, error) {
	if e.Checksum == "" || e.Checksum == sqlfile.Checksum(mig.Content) {
		return false, nil
	}
	content, err := r.st.Content(ctx, module, e.Version)
	switch {
	case errors.Is(err, state.ErrNoContent):
		return true, nil
	case err != nil:
		return false, err
	}

	return !sqlfile.SameStatements(content, string(mig.Content)), nil
}

func (r *run) migrationPlan(mig *Migration, step Step) (*MigrationPlan, error) {
	mp := &MigrationPlan{
		Version: mig.Version, Path: mig.Path, Step: step, Aliases: mig.Aliases,
		Source: string(mig.Content), checksum: sqlfile.Checksum(mig.Content),
	}
	if step == StepExecute {
		var err error
		if mp.SQL, err = r.prepare(&mig.File); err != nil {
			return nil, err
		}
		mp.Destructive = rules.Destructive(r.p, &mig.File)
	}

	return mp, nil
}

// planObjects plans the schema objects of the bootstrapped modules in order C
// (bootstrapOrder): each module's part in its plan, the tail in the plan's tail.
func (r *run) planObjects(plan *Plan, modules []string) error {
	body, tail, err := r.bootstrapOrder(modules)
	if err != nil {
		return err
	}
	for _, mp := range plan.Modules {
		if mp.Action != ActionBootstrap {
			continue
		}
		if mp.Schema, err = r.filePlans(body[mp.Name]); err != nil {
			return err
		}
	}
	if plan.Tail.Objects, err = r.filePlans(tail); err != nil {
		return err
	}
	if !r.ro.explain {
		return nil
	}
	for _, mp := range plan.Modules {
		if mp.Action == ActionBootstrap {
			mp.Objects = r.explain(plan, mp)
		}
	}

	return nil
}

// filePlans plans the files of a group of objects in order (a module's part, the tail),
// each with its level in the group.
func (r *run) filePlans(objs []*object) ([]*FilePlan, error) {
	out := make([]*FilePlan, 0, len(objs))
	levels := make(map[string]int, len(objs))
	for _, o := range objs {
		levels[o.name] = 0
	}
	for _, o := range objs {
		level := 1
		for _, to := range o.after {
			if l, ok := levels[to]; ok {
				level = max(level, l+1)
			}
		}
		levels[o.name] = level
		fp := &FilePlan{
			Module: o.module, Object: o.name, Path: o.file.Path, Class: string(o.class.Class), Skipped: o.skipped != "",
			Source: string(o.file.Content), level: level,
		}
		if !fp.Skipped {
			var err error
			if fp.SQL, err = r.prepare(o.file); err != nil {
				return nil, err
			}
		}
		out = append(out, fp)
	}

	return out, nil
}

// planAdopt plans Adopt (CLI.md, "adopt"): selected modules must not be installed and
// must have schema/ (an empty module is adopted with nothing to compare) and
// preconditions must hold. A module whose migrations are all done (applied by the
// previous migrator, adopt.previous, or recorded by an interrupted adopt) has every
// schema object and matches schema.lock now; one with migrations left to execute is
// checked after they ran (adoptChecked).
func (r *run) planAdopt(ctx context.Context, snap *snapshot) (*Plan, error) {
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
	prev, err := r.previous(ctx)
	if err != nil {
		return nil, err
	}

	plan := &Plan{Mode: snap.mode, Adopt: true}
	var now []string
	for _, name := range r.order {
		m := r.p.Module(name)
		mp, err := r.adoptModule(m, snap.journal.Module(name), prev)
		if err != nil {
			return nil, err
		}
		if !mp.checkAfter {
			now = append(now, name)
		}
		plan.Modules = append(plan.Modules, mp)
	}
	if err := r.adoptable(ctx, now); err != nil {
		return nil, err
	}

	return plan, nil
}

// adoptable checks that every schema object of the modules exists and matches
// schema.lock of its module.
func (r *run) adoptable(ctx context.Context, modules []string) error {
	_, missing, err := r.existingObjects(ctx, modules)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return &MissingObjectsError{Objects: flatten(modules, missing)}
	}
	if err := r.checkLocks(ctx, modules, nil); err != nil {
		return fmt.Errorf("cannot adopt: %w", err)
	}

	return nil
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
