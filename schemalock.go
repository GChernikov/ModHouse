package modhouse

import (
	"context"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// checkLocks compares every schema object of the selected modules (not skipped by
// tag) with schema.lock of its module (docs/spec/CLI.md, "adopt", step 3): the
// canonical DDL of the live object with the canonical DDL of the lock entry, its
// placeholders expanded with the vars of this environment and formatted by this server.
func (r *run) checkLocks(ctx context.Context) error {
	k, err := ddl.NewCanonicalizer(ctx, r.e.db, nil)
	if err != nil {
		return err
	}
	lockErr := &SchemaLockError{}
	for _, name := range r.order {
		m := r.p.Module(name)
		if len(m.SchemaFiles()) == 0 {
			continue // an empty module: nothing to compare
		}
		if m.LockErr != nil {
			return m.LockErr
		}
		if m.Lock == nil {
			lockErr.NoLock = append(lockErr.NoLock, name)

			continue
		}
		for _, o := range r.moduleObjects(m) {
			entry, ok := m.Lock.Objects[o.name]
			if !ok {
				lockErr.Mismatched = append(lockErr.Mismatched, name+"/"+o.name+" (not in schema.lock)")

				continue
			}
			raw, err := ddl.ShowCreate(ctx, r.e.db, o.name)
			if err != nil {
				return err
			}
			live, err := k.Canonical(ctx, raw)
			if err != nil {
				return fmt.Errorf("%s: %w", o.name, err)
			}
			want, err := r.e.lockDDL(ctx, k, entry.DDL)
			if err != nil {
				return fmt.Errorf("schema.lock of %s, %s: %w", name, o.name, err)
			}
			same, err := k.Same(ctx, want, live)
			if err != nil {
				return fmt.Errorf("%s: %w", o.name, err)
			}
			if !same {
				obj := name + "/" + o.name
				lockErr.Mismatched = append(lockErr.Mismatched, obj)
				lockErr.Diffs = append(lockErr.Diffs, DDLDiff{
					Object: obj, Source: want, Target: live,
					Diff: k.LineDiff(ctx, want, live),
				})
			}
		}
	}
	if len(lockErr.NoLock) > 0 || len(lockErr.Mismatched) > 0 {
		return lockErr
	}

	return nil
}

// lockDDL returns the canonical DDL of a schema.lock entry in this environment: its
// placeholders expanded with the values of the Engine, formatted by this server.
func (e *Engine) lockDDL(ctx context.Context, k *ddl.Canonicalizer, entry string) (string, error) {
	lookup := envsub.Lookup(func(string) (string, bool) { return "", false })
	if e.opts.vars != nil {
		lookup = e.opts.vars.LookupVar
	}
	expanded, err := sqlfile.Expand(entry, lookup)
	if err != nil {
		return "", err //nolint:wrapcheck // names the variable and line
	}

	return k.Canonical(ctx, expanded)
}

// CheckSchemaLock compares the objects of schema/ of the selected modules (without
// their dependencies; not skipped by tag) in the Engine's database with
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
	r.order = slices.DeleteFunc(r.order, func(n string) bool { return len(r.moduleObjects(r.p.Module(n))) == 0 })

	return r.checkLocks(ctx)
}

// StateTables returns the names of the state tables.
func (e *Engine) StateTables() StateTables { return e.opts.tables }
