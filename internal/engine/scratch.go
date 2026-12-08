package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// InstallScratch installs the selected modules (with their dependencies) into the
// Engine's database, which must be an empty scratch database: first from BaseFS, the
// modules at an earlier revision (none or without the modules: skipped), then the
// Engine's modules on top, so that new migrations run. Every
// object is installed unless SkipTags is given, in order C by the references of the
// schema files (schema.lock is what schema refresh writes). With DumpConfig.DatabaseVar, that
// variable is set to the scratch database. No verify, no lock. Used by schema refresh
// and check consistency.
func (e *Engine) InstallScratch(ctx context.Context, opts ...RunOption) error {
	_, err := e.installScratch(ctx, nil, opts...)
	return err
}

// installScratch optionally returns the executed history of the successful
// serial installs, without instrumentation in the regular install path.
func (e *Engine) installScratch(ctx context.Context, history *[]sqlfile.Script, opts ...RunOption) (*Engine, error) {
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return nil, err
	}
	if len(tables) > 0 {
		return nil, ErrDatabaseNotEmpty
	}
	head, err := e.ForScratch(ctx)
	if err != nil {
		return nil, err
	}
	// BaseFS is what to install first, not a base for the rules of the installs.
	scratchOpts := append(slices.Clone(opts), BaseFS(nil), NoVerify(), NoLock(), sourceOrder())
	ro := newRunOptions(opts)
	if history != nil {
		// History is only used by refresh, where no script can be skipped by
		// a dry run or an AroundMigration callback, and execution is serial.
		scratchOpts = append(scratchOpts, oneByOne(), checkSource())
	}
	if base := ro.base; base != nil {
		baseEng := &Engine{db: e.db, fsys: base, opts: head.opts}
		bp, err := baseEng.Load()
		switch {
		case errors.Is(err, ErrNoModules):
		case err != nil:
			return nil, fmt.Errorf("base: %w", err)
		default:
			present := slices.DeleteFunc(slices.Clone(ro.modules), func(m string) bool { return bp.Module(m) == nil })
			if len(present) > 0 || len(ro.modules) == 0 {
				baseOpts := append(slices.Clone(scratchOpts), Modules(present...), AroundMigration(nil))
				plan, err := baseEng.Install(ctx, baseOpts...)
				if err != nil {
					return nil, fmt.Errorf("install base: %w", err)
				}
				plan.appendHistory(history)
			}
		}
	}
	if ro.afterBase != nil {
		if err := ro.afterBase(ctx); err != nil {
			return nil, err
		}
	}
	plan, err := head.Install(ctx, scratchOpts...)
	if err != nil {
		return nil, fmt.Errorf("install HEAD: %w", err)
	}
	plan.appendHistory(history)

	return head, nil
}

// ForScratch returns the Engine with DumpConfig.DatabaseVar set to the current database
// of its connection: the schema refers to its own database through the variable, here a
// scratch database (which a dump turns back into the variable). InstallScratch, schema
// refresh and modhouse check install with it.
func (e *Engine) ForScratch(ctx context.Context) (*Engine, error) {
	opts := e.opts
	if v := opts.dump.DatabaseVar; v != "" {
		name, err := ddl.CurrentDatabase(ctx, e.db)
		if err != nil {
			return nil, err
		}
		opts.vars = overrideVar{VarSource: opts.vars, name: v, value: name}
	}

	return &Engine{db: e.db, fsys: e.fsys, opts: opts}, nil
}

// overrideVar defines one variable on top of a VarSource (which may be nil).
type overrideVar struct {
	VarSource

	name, value string
}

func (o overrideVar) LookupVar(name string) (string, bool) {
	if name == o.name {
		return o.value, true
	}
	if o.VarSource == nil {
		return "", false
	}

	return o.VarSource.LookupVar(name)
}

// rollbackFrom rolls back the applied versions of module from version on, newest first,
// whatever allow_rollback says: the versions of one module, not those of its dependents
// (Rollback).
func (e *Engine) rollbackFrom(ctx context.Context, module string, version int64, opts []RunOption) error {
	r, err := e.begin(ctx, opts, unvalidated)
	if err != nil {
		return err
	}
	_, err = r.rollback(ctx, func(j state.Journal) ([]appliedVersion, error) {
		return slices.DeleteFunc(applied(j), func(a appliedVersion) bool {
			return a.module != module || a.event.Version < version
		}), nil
	})

	return err
}

// DownUp runs, in a scratch database InstallScratch filled, the Down sections of the
// migrations of each module from its version, that version included (modules in reverse
// install order), calls afterDown, then installs again so that those migrations run
// once more (check consistency, rule down_roundtrip). A failed Down or Up is returned
// as a *RoundtripError.
func (e *Engine) DownUp(ctx context.Context, from map[string]int64, afterDown func(context.Context) error,
	opts ...RunOption,
) error {
	head, err := e.ForScratch(ctx)
	if err != nil {
		return err
	}
	p, err := head.Load()
	if err != nil {
		return err
	}
	_, order, err := selectModules(p, nil)
	if err != nil {
		return err
	}
	for _, m := range slices.Backward(order) {
		v, ok := from[m]
		if !ok {
			continue
		}
		if err := head.rollbackFrom(ctx, m, v, append(slices.Clone(opts), Modules(m), NoLock())); err != nil {
			return &RoundtripError{Step: "Down", Module: m, Err: err}
		}
	}
	if err := afterDown(ctx); err != nil {
		return err
	}
	scratchOpts := append(slices.Clone(opts), BaseFS(nil), NoVerify(), NoLock(), sourceOrder())
	if _, err := head.Install(ctx, scratchOpts...); err != nil {
		return &RoundtripError{Step: "Up", Err: err}
	}

	return nil
}

// RoundtripError is a Down or the Up after it that failed in DownUp: a finding of rule
// down_roundtrip, not a failure of the run.
type RoundtripError struct {
	Step   string // Down or Up
	Module string // the module rolled back (Down)
	Err    error
}

func (e *RoundtripError) Error() string {
	if e.Module != "" {
		return fmt.Sprintf("%s of module %s: %v", e.Step, e.Module, e.Err)
	}

	return fmt.Sprintf("%s again: %v", e.Step, e.Err)
}

// Code is the code of the error (errcode).
func (*RoundtripError) Code() string { return "inconsistent" }

func (e *RoundtripError) Unwrap() error { return e.Err }
