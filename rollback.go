package modhouse

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/goose"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// Rollback runs the Down sections of applied migrations as applied (the content in
// the journal) and records rollback events (docs/spec/CLI.md, "rollback"):
//
//   - version > 0: that version and every newer applied version of its module (with
//     AcrossModules: of all modules), newest first; Modules is only a cross-check;
//   - version 0: the most recently applied migration (within Modules if given).
//
// A version without Down stops the rollback before anything runs. Requires
// WithAllowRollback(true).
func (e *Engine) Rollback(ctx context.Context, version int64, opts ...RunOption) (*RollbackPlan, error) {
	if !e.opts.allowRollback {
		return nil, ErrRollbackNotAllowed
	}
	r, err := e.begin(ctx, opts, false)
	if err != nil {
		return nil, err
	}
	plan, err := r.planRollback(ctx, version)
	if err != nil || r.ro.dryRun {
		return plan, err
	}
	var scripts []script
	for _, s := range plan.Steps {
		scripts = append(scripts, script{s.SQL, sqlfile.Down})
	}
	if err := r.preflight(ctx, scripts, nil); err != nil {
		return nil, err
	}
	err = r.locked(ctx, func(ctx context.Context) error {
		if plan, err = r.planRollback(ctx, version); err != nil {
			return err
		}
		if err := r.awaitDDL(ctx); err != nil {
			return err
		}
		runner := r.runner()
		for _, s := range plan.Steps {
			if err := runner.Down(ctx, s.gooseMigration()); err != nil {
				return err
			}
			r.e.opts.logger.InfoContext(ctx, "migration", "module", s.Module, "file", s.File, "outcome", "rolled back")
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return plan, nil
}

func (s *RollbackStep) gooseMigration() goose.Migration {
	return goose.Migration{
		Module: s.Module, Version: s.Version, File: s.File, Content: s.content, Checksum: s.checksum, SQL: s.SQL,
	}
}

// appliedVersion is an applied migration version found in the journal.
type appliedVersion struct {
	module string
	event  state.Event
}

// applied lists the applied migration versions (without 0) of all modules in the
// journal.
func applied(j state.Journal) []appliedVersion {
	var out []appliedVersion
	for _, m := range j.Modules() {
		ms := j.Module(m)
		for _, v := range ms.AppliedVersions() {
			e, _ := ms.Applied(v)
			out = append(out, appliedVersion{module: m, event: e})
		}
	}

	return out
}

func (r *run) managedJournal(ctx context.Context) (state.Journal, error) {
	snap, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if snap.mode != ModeManaged {
		return nil, ErrNotManaged
	}

	return snap.journal, nil
}

// findApplied returns the module of an applied version, cross-checked with Modules.
func (r *run) findApplied(all []appliedVersion, version int64) (appliedVersion, error) {
	i := slices.IndexFunc(all, func(a appliedVersion) bool { return a.event.Version == version })
	if i < 0 {
		return appliedVersion{}, &NotAppliedError{Version: version}
	}
	if len(r.ro.modules) > 0 && !slices.Contains(r.ro.modules, all[i].module) {
		return appliedVersion{}, &NotAppliedError{Version: version, Module: all[i].module}
	}

	return all[i], nil
}

func (r *run) planRollback(ctx context.Context, version int64) (*RollbackPlan, error) {
	j, err := r.managedJournal(ctx)
	if err != nil {
		return nil, err
	}
	all := applied(j)

	targets, err := r.rollbackTargets(all, version)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(targets, func(a, b appliedVersion) int { return cmp.Compare(b.event.Version, a.event.Version) })

	plan := &RollbackPlan{}
	var noDown []string
	for _, t := range targets {
		step, ok, err := r.rollbackStep(ctx, t)
		if err != nil {
			return nil, err
		}
		if !ok {
			noDown = append(noDown, t.module+"/"+t.event.File)
		}
		plan.Steps = append(plan.Steps, step)
	}
	if len(noDown) > 0 {
		return nil, &NoDownError{Versions: noDown}
	}

	return plan, nil
}

// rollbackTargets selects the versions to roll back (see Rollback).
func (r *run) rollbackTargets(all []appliedVersion, version int64) ([]appliedVersion, error) {
	if version > 0 {
		found, err := r.findApplied(all, version)
		if err != nil {
			return nil, err
		}
		var out []appliedVersion
		for _, a := range all {
			if a.event.Version >= version && (r.ro.acrossModules || a.module == found.module) {
				out = append(out, a)
			}
		}

		return out, nil
	}
	var last *appliedVersion
	for i, a := range all {
		if len(r.ro.modules) > 0 && !slices.Contains(r.ro.modules, a.module) {
			continue
		}
		if last == nil || a.event.EventAt.After(last.event.EventAt) {
			last = &all[i]
		}
	}
	if last == nil {
		return nil, ErrNothingToRollBack
	}

	return []appliedVersion{*last}, nil
}

// rollbackStep loads the applied content of a version; ok is false without Down.
func (r *run) rollbackStep(ctx context.Context, a appliedVersion) (*RollbackStep, bool, error) {
	content, err := r.st.Content(ctx, a.module, a.event.Version)
	if err != nil {
		return nil, false, err
	}
	step := &RollbackStep{
		Module: a.module, Version: a.event.Version, File: a.event.File, content: content, checksum: a.event.Checksum,
	}
	if !sqlfile.HasDown(content) {
		return step, false, nil
	}
	if step.SQL, err = sqlfile.Prepare(content, r.e.lookup()); err != nil {
		return nil, false, fmt.Errorf("%s/%s: %w", a.module, a.event.File, err)
	}

	return step, true, nil
}

// Reapply runs the Down section of an applied version as applied, then the Up section
// of its current file, and records a rollback and a reapply event; then the changed
// repeatables of the module run (docs/spec/CLI.md, "reapply"). Newer versions stay
// applied. Requires WithAllowRollback(true).
func (e *Engine) Reapply(ctx context.Context, version int64, opts ...RunOption) (*ReapplyPlan, error) {
	if !e.opts.allowRollback {
		return nil, ErrRollbackNotAllowed
	}
	r, err := e.begin(ctx, opts, true)
	if err != nil {
		return nil, err
	}
	plan, err := r.planReapply(ctx, version)
	if err != nil || r.ro.dryRun {
		return plan, err
	}
	scripts := append([]script{{plan.Down.SQL, sqlfile.Down}, {plan.Up.SQL, sqlfile.Up}},
		repeatableScripts(plan.Repeatables)...)
	if err := r.preflight(ctx, scripts, nil); err != nil {
		return nil, err
	}
	err = r.locked(ctx, func(ctx context.Context) error {
		if plan, err = r.planReapply(ctx, version); err != nil {
			return err
		}
		if err := r.awaitDDL(ctx); err != nil {
			return err
		}
		runner := r.runner()
		if err := runner.Down(ctx, plan.Down.gooseMigration()); err != nil {
			return err
		}
		if err := runner.Up(ctx, r.gooseMigration(plan.Down.Module, plan.Up), state.Reapply); err != nil {
			return err
		}
		r.e.opts.logger.InfoContext(ctx, "migration", "module", plan.Down.Module, "file", plan.Up.Path,
			"outcome", "reapplied")

		return r.repeatables(ctx, runner, &ModulePlan{Name: plan.Down.Module, Repeatables: plan.Repeatables})
	})
	if err != nil {
		return nil, err
	}

	return plan, nil
}

func (r *run) planReapply(ctx context.Context, version int64) (*ReapplyPlan, error) {
	if version <= 0 {
		return nil, &NotAppliedError{Version: version}
	}
	j, err := r.managedJournal(ctx)
	if err != nil {
		return nil, err
	}
	a, err := r.findApplied(applied(j), version)
	if err != nil {
		return nil, err
	}
	down, ok, err := r.rollbackStep(ctx, a)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &NoDownError{Versions: []string{a.module + "/" + a.event.File}}
	}
	m := r.p.Module(a.module)
	if m == nil {
		return nil, &MissingFileError{Module: a.module, Version: version}
	}
	i := slices.IndexFunc(m.Migrations, func(mig *Migration) bool { return mig.Version == version })
	if i < 0 {
		return nil, &MissingFileError{Module: a.module, Version: version}
	}
	up, err := r.migrationPlan(m.Migrations[i], StepExecute)
	if err != nil {
		return nil, err
	}
	reps, err := r.st.Repeatables(ctx)
	if err != nil {
		return nil, err
	}
	rps, err := r.planRepeatables(m, &snapshot{repeatables: reps}, StepExecute)
	if err != nil {
		return nil, err
	}

	return &ReapplyPlan{Down: down, Up: up, Repeatables: rps}, nil
}

// Unlock deletes the lock row unconditionally (after a crashed run) and returns the
// removed owner, "" when the lock was free.
func (e *Engine) Unlock(ctx context.Context) (string, error) {
	if e.db == nil {
		return "", ErrNoDatabase
	}

	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return "", err
	}

	return state.New(e.db, e.stateConfig(srv)).Unlock(ctx)
}
