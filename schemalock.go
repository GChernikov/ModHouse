package modhouse

import (
	"context"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
)

// checkLocks compares every schema object of the selected modules (phases not skipped
// by tag) with schema.lock of its module (docs/spec/CLI.md, "adopt", step 3).
func (r *run) checkLocks(ctx context.Context) error {
	db, err := ddl.CurrentDatabase(ctx, r.e.db)
	if err != nil {
		return err
	}
	lockErr := &SchemaLockError{}
	for _, name := range r.order {
		m := r.p.Module(name)
		if len(m.SchemaFiles()) == 0 {
			continue // an empty module: nothing to compare
		}
		if m.Lock == nil {
			lockErr.NoLock = append(lockErr.NoLock, name)

			continue
		}
		for _, o := range r.schemaObjects(m) {
			entry, ok := m.Lock.Objects[o.name]
			if !ok {
				lockErr.Mismatched = append(lockErr.Mismatched, name+"/"+o.name+" (not in schema.lock)")

				continue
			}
			raw, err := ddl.ShowCreate(ctx, r.e.db, o.name)
			if err != nil {
				return err
			}
			if ddl.LockHash(raw, db, r.e.opts.dumpRules, r.e.dumpVars()) != entry.DDLSHA256 {
				lockErr.Mismatched = append(lockErr.Mismatched, name+"/"+o.name)
			}
		}
	}
	if len(lockErr.NoLock) > 0 || len(lockErr.Mismatched) > 0 {
		return lockErr
	}

	return nil
}

// CheckSchemaLock compares the objects of schema/ of the selected modules (without
// their dependencies; phases not skipped by tag) in the Engine's database with
// schema.lock of their modules, as adopt does. Modules without schema objects need no
// schema.lock. Differences are returned as *SchemaLockError. No modhouse state is read.
func (e *Engine) CheckSchemaLock(ctx context.Context, opts ...RunOption) error {
	r, err := e.begin(ctx, opts, false)
	if err != nil {
		return err
	}
	if selected := r.ro.modules; len(selected) > 0 {
		r.order = slices.DeleteFunc(r.order, func(n string) bool { return !slices.Contains(selected, n) })
	}
	r.order = slices.DeleteFunc(r.order, func(n string) bool { return len(r.schemaObjects(r.p.Module(n))) == 0 })

	return r.checkLocks(ctx)
}

// StateTables returns the names of the state tables.
func (e *Engine) StateTables() StateTables { return e.opts.tables }
