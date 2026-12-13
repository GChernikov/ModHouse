package engine

import (
	"context"
	"strings"
)

// BoundaryError is returned by Dump of a module with migrations when nothing proves
// which of them the dumped database has: a lock that claimed them all would make a fresh
// install record migrations whose effect schema/ lacks. Nothing is written.
type BoundaryError struct {
	Module string
	Reason string
}

func (e *BoundaryError) Error() string {
	return "module " + e.Module + " has migrations, and " + e.Reason + ": schema.lock would claim migrations " +
		"the dumped schema may lack. Dump into a module without migrations, write the files with schema " +
		"refresh, or name the migrations a previous migrator applied (adopt.previous)"
}

// Code is the code of the error (errcode).
func (*BoundaryError) Code() string { return codeDumpRefused }

// dumpBoundary returns the last migration of m whose effect the dumped database has, as
// its journal (modhouse_versions) or the previous migrator (adopt.previous) tells, never
// as the files do; 0 for a module without migrations. The applied migrations must come
// first in the order of the module. A partial dump proves nothing about the module: it
// keeps the boundary of the lock it merges into.
func (e *Engine) dumpBoundary(ctx context.Context, m *Module, partial bool) (int64, error) {
	if m.LastMigration() == 0 {
		return 0, nil
	}
	if partial {
		if m.Lock == nil {
			return 0, &BoundaryError{Module: m.Name, Reason: "a partial dump (--objects) without a schema.lock to " +
				"merge into does not tell which of them it includes"}
		}

		return m.Lock.Migration, nil
	}
	r, err := e.begin(ctx, []RunOption{Modules(m.Name)}, unvalidated)
	if err != nil {
		return 0, err
	}
	snap, err := r.snapshot(ctx)
	if err != nil {
		return 0, err
	}
	ms := snap.journal.Module(m.Name)
	prev, err := r.previous(ctx)
	if err != nil {
		return 0, err
	}
	if !ms.Installed() && prev == nil {
		return 0, &BoundaryError{Module: m.Name, Reason: "the journal of the database does not have the module"}
	}
	var (
		boundary int64
		missing  []string
	)
	for _, mig := range m.Migrations {
		if !mig.Valid {
			continue
		}
		_, done := ms.Applied(mig.Version)
		if done || appliedBy(prev, mig) == all {
			if len(missing) > 0 {
				return 0, &BoundaryError{Module: m.Name, Reason: "the database has " + mig.Path + " but not " +
					strings.Join(missing, ", ")}
			}
			boundary = mig.Version

			continue
		}
		missing = append(missing, mig.Path)
	}

	return boundary, nil
}
