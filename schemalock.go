package modhouse

import (
	"context"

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
