package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/state"
)

// unprovenBoundary refuses a dump of a module with migrations when nothing proves which of
// them the dumped files include: a fresh install would record migrations whose effect
// schema/ lacks, or run again those it has.
func unprovenBoundary(m *Module, reason string) error {
	return refuseDump("module %s has migrations, and %s: schema.lock would claim migrations the dumped schema may "+
		"lack. Dump into a module without migrations, or write the files with schema refresh", m.Name, reason)
}

// dumpBoundary returns the last migration of m whose effect the dumped database has, as
// the journal (modhouse_versions) of the module tells, never as the files do; 0 for a
// module without migrations. The applied migrations must come first in the order of the
// module. A partial dump merges into the lock, so both must have the same boundary.
func (e *Engine) dumpBoundary(ctx context.Context, m *Module, partial bool) (int64, error) {
	if m.LastMigration() == 0 {
		return 0, nil
	}
	refuse := func(reason string) (int64, error) { return 0, unprovenBoundary(m, reason) }
	if partial && m.Lock == nil {
		return refuse("a partial dump (--objects) has no schema.lock to merge into")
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
	switch {
	case ms.Installed():
	case len(ms.Latest) > 0:
		return refuse("an install or adoption of it was interrupted: finish it first")
	default:
		return refuse("the journal of the database does not have the module")
	}
	done, reason, err := r.appliedByJournal(ctx, m, ms)
	if err != nil {
		return 0, err
	}
	if reason == "" {
		reason = historyGap(m, done)
	}
	if reason != "" {
		return refuse(reason)
	}
	var boundary int64
	for v := range done {
		boundary = max(boundary, v)
	}
	if partial && boundary != m.Lock.Migration {
		return refuse(fmt.Sprintf("the database is at migration %d, the schema.lock a partial dump (--objects) merges "+
			"into at %d: dump the whole module", boundary, m.Lock.Migration))
	}

	return boundary, nil
}

// appliedByJournal returns the migrations of an installed module its journal has applied,
// or the reason why their files do not tell what the database has: a version whose
// latest event is failed or unknown, with its file or without (deleted since), may have
// changed a part of the schema.
func (r *run) appliedByJournal(ctx context.Context, m *Module, ms *state.ModuleState) (map[int64]bool, string, error) {
	for _, v := range slices.Sorted(maps.Keys(ms.Latest)) {
		if e := ms.Latest[v]; e.Action == state.Failed || e.Action == state.Unknown {
			reason := fmt.Sprintf("migration %d (%s) %s and may have changed a part of the schema", v, e.File, e.Action)

			return nil, reason, nil
		}
	}
	for _, w := range withoutFile(m, ms) {
		if w.NewerThanFiles {
			return nil, "the database has " + w.File + ", newer than every file of the module", nil
		}
	}
	done := make(map[int64]bool)
	for _, mig := range m.Migrations {
		e, ok := ms.Applied(mig.Version)
		if !ok {
			continue
		}
		if e.Checksum == "" {
			return nil, "the journal has no checksum of " + mig.Path, nil
		}
		edited, err := r.edited(ctx, m.Name, e, mig)
		if err != nil {
			return nil, "", err
		}
		if edited {
			return nil, mig.Path + " was edited after the database applied it", nil
		}
		done[mig.Version] = true
	}

	return done, "", nil
}

// historyGap tells which migrations are missing before one that is done, "" when the done
// ones come first.
func historyGap(m *Module, done map[int64]bool) string {
	var missing []string
	for _, mig := range m.Migrations {
		switch {
		case !mig.Valid:
		case !done[mig.Version]:
			missing = append(missing, mig.Path)
		case len(missing) > 0:
			return "the database has " + mig.Path + " but not " + strings.Join(missing, ", ")
		}
	}

	return ""
}
