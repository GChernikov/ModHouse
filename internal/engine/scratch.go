package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
)

// InstallScratch installs the selected modules (with their dependencies) into the
// Engine's database, which must be an empty scratch database: first from BaseFS, the
// modules at an earlier revision (none or without the modules: skipped), then the
// Engine's modules on top, so that new migrations and changed repeatables run. Every
// object is installed unless SkipTags is given, in order C by the references of the
// schema files (schema.lock is what schema refresh writes). With DumpConfig.DatabaseVar, that
// variable is set to the scratch database. No verify, no lock. Used by schema refresh
// and check consistency.
func (e *Engine) InstallScratch(ctx context.Context, opts ...RunOption) error {
	if e.db == nil {
		return ErrNoDatabase
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return err
	}
	if len(tables) > 0 {
		return ErrDatabaseNotEmpty
	}
	head, err := e.ForScratch(ctx)
	if err != nil {
		return err
	}
	// BaseFS is what to install first, not a base for the rules of the installs.
	scratchOpts := append(slices.Clone(opts), BaseFS(nil), NoVerify(), NoLock(), sourceOrder())
	ro := newRunOptions(opts)
	if base := ro.base; base != nil {
		// The base was named by the conventions of its time: naming, turned on since,
		// would refuse it (the head is checked by it).
		baseOpts := head.opts
		baseOpts.naming = project.Naming{}
		baseEng := &Engine{db: e.db, fsys: base, opts: baseOpts}
		bp, err := baseEng.Load()
		switch {
		case errors.Is(err, ErrNoModules):
		case err != nil:
			return fmt.Errorf("base: %w", err)
		default:
			var present []string
			for _, m := range ro.modules {
				if bp.Module(m) != nil {
					present = append(present, m)
				}
			}
			if len(present) > 0 || len(ro.modules) == 0 {
				if _, err := baseEng.Install(ctx, append(scratchOpts, Modules(present...))...); err != nil {
					return fmt.Errorf("install base: %w", err)
				}
			}
		}
	}
	if ro.afterBase != nil {
		if err := ro.afterBase(ctx); err != nil {
			return err
		}
	}
	if _, err := head.Install(ctx, scratchOpts...); err != nil {
		return fmt.Errorf("install HEAD: %w", err)
	}

	return nil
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
