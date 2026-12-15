package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// checkLocks compares every schema object of modules (not skipped by tag) with
// schema.lock of its module (docs/spec/CLI.md, "adopt", step 3): the canonical DDL of
// the live object with the canonical DDL of the lock entry, its placeholders expanded
// with the vars of this environment and formatted by this server. With only, just the
// objects it holds are compared (those that exist), and a missing lock is not reported.
func (r *run) checkLocks(ctx context.Context, modules []string, only map[string]bool) error {
	k, err := ddl.NewCanonicalizer(ctx, r.e.db, nil)
	if err != nil {
		return err
	}
	lockErr := &SchemaLockError{}
	for _, name := range modules {
		m := r.p.Module(name)
		if len(m.SchemaFiles()) == 0 {
			continue // an empty module: nothing to compare
		}
		if m.LockErr != nil {
			return m.LockErr
		}
		if m.Lock == nil {
			if only == nil {
				lockErr.NoLock = append(lockErr.NoLock, name)
			}

			continue
		}
		for _, o := range r.moduleObjects(m) {
			if only != nil && !only[o.name] {
				continue
			}
			entry, ok := m.Lock.Objects[o.name]
			if !ok {
				lockErr.Mismatched = append(lockErr.Mismatched, name+"/"+o.name+" (not in schema.lock)")

				continue
			}
			d, err := r.compareLockEntry(ctx, k, name, o.name, entry.DDL)
			if err != nil {
				return err
			}
			if d != nil {
				lockErr.Mismatched = append(lockErr.Mismatched, d.Object)
				lockErr.Diffs = append(lockErr.Diffs, *d)
			}
		}
	}
	if len(lockErr.NoLock) > 0 || len(lockErr.Mismatched) > 0 {
		return lockErr
	}

	return nil
}

// compareLockEntry compares the live object of module with its schema.lock entry; nil
// when they agree.
func (r *run) compareLockEntry(ctx context.Context, k *ddl.Canonicalizer, module, object, entry string,
) (*DDLDiff, error) {
	raw, err := ddl.ShowCreate(ctx, r.e.db, object)
	if err != nil {
		return nil, err
	}
	live, err := k.Canonical(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", object, err)
	}
	want, err := r.e.lockDDL(ctx, k, entry)
	if err != nil {
		return nil, fmt.Errorf("schema.lock of %s, %s: %w", module, object, err)
	}
	d, err := compareDDL(ctx, k, module+"/"+object, want, live)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", object, err)
	}
	if d == nil && ddl.HiddenOnly(want, live) {
		r.e.opts.logger.InfoContext(ctx, "schema.lock entry matches except values one side hides (not compared)",
			"module", module, "object", object)
	}

	return d, nil
}

// lockDDL returns the canonical DDL of a schema.lock entry in this environment: its
// placeholders expanded with the values of the Engine, formatted by this server.
func (e *Engine) lockDDL(ctx context.Context, k *ddl.Canonicalizer, entry string) (string, error) {
	expanded, err := sqlfile.Expand(entry, e.lookup())
	if err != nil {
		return "", err //nolint:wrapcheck // names the variable and line
	}
	e.redact.Add(entry, e.lookup())
	c, err := k.Canonical(ctx, expanded)

	return c, e.redact.Wrap(err) //nolint:wrapcheck // the caller names the object
}

// CheckSchemaLock compares the objects of schema/ of the selected modules (without
// their dependencies; not skipped by tag) in the Engine's database with
// schema.lock of their modules, as adopt does. Modules without schema objects need no
// schema.lock. So are the migrations a schema.lock does not include (Stale): a fresh
// install runs them after the bootstrap; even when both databases agree, no schema
// file includes the migration. Differences are returned as *SchemaLockError. No modhouse
// state is read.
func (e *Engine) CheckSchemaLock(ctx context.Context, opts ...RunOption) error {
	r, err := e.schemaLockRun(ctx, opts, nativeProject)
	if err != nil {
		return err
	}
	stale := staleForModules(r.p, r.order)
	err = r.checkStructuralLocks(ctx)
	if len(stale) == 0 {
		return err
	}
	lockErr := &SchemaLockError{}
	if err != nil && !errors.As(err, &lockErr) {
		return err
	}
	lockErr.Stale = stale

	return lockErr
}

// CheckCatalogLock compares only the structural lock entries. The native
// migration boundary is an adapter concern and is not evidence of DDL equality.
func (e *Engine) CheckCatalogLock(ctx context.Context, opts ...RunOption) error {
	r, err := e.schemaLockRun(ctx, opts, catalogProject)
	if err != nil {
		return err
	}

	return r.checkStructuralLocks(ctx)
}

// CheckMigrationBoundary checks the native version metadata without a database.
// It is not a structural check and is only needed by the native adapter.
func (e *Engine) CheckMigrationBoundary(opts ...RunOption) error {
	p, err := e.Load()
	if err != nil {
		return err
	}
	ro := newRunOptions(opts)
	_, order, err := selectModules(p, ro.modules)
	if err != nil {
		return err
	}
	stale := staleForModules(p, lockModules(order, ro.modules))
	if len(stale) != 0 {
		return &SchemaLockError{Stale: stale}
	}

	return nil
}

func staleForModules(p *Project, modules []string) []string {
	stale := make([]string, 0, len(modules))
	for _, n := range modules {
		stale = append(stale, staleLockMigrations(p.Module(n))...)
	}

	return stale
}

// schemaLockRun selects exactly the requested modules, not their dependencies.
func (e *Engine) schemaLockRun(ctx context.Context, opts []RunOption, scope projectScope) (*run, error) {
	r, err := e.beginScoped(ctx, opts, unvalidated, scope)
	if err != nil {
		return nil, err
	}
	r.order = lockModules(r.order, r.ro.modules)

	return r, nil
}

func lockModules(order, selected []string) []string {
	if len(selected) == 0 {
		return order
	}

	return slices.DeleteFunc(order, func(n string) bool { return !slices.Contains(selected, n) })
}

func (r *run) checkStructuralLocks(ctx context.Context) error {
	modules := make([]string, 0, len(r.order))
	for _, name := range r.order {
		if len(r.moduleObjects(r.p.Module(name))) != 0 {
			modules = append(modules, name)
		}
	}

	return r.checkLocks(ctx, modules, nil)
}

// staleLockMigrations returns the valid migrations beyond the lock boundary,
// even when all schema objects are skipped by tag.
func staleLockMigrations(m *Module) []string {
	if m.Lock == nil {
		return nil
	}
	var out []string
	for _, mig := range m.Migrations {
		if mig.Valid && mig.Version > m.Lock.Migration {
			out = append(out, m.Name+"/"+mig.Path)
		}
	}

	return out
}
