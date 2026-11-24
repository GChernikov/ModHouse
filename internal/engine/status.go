package engine

import (
	"context"
	"time"

	"github.com/gchernikov/modhouse/internal/state"
)

// Status is the state of the selected modules (docs/spec/CLI.md, "status").
type Status struct {
	Mode    Mode            `json:"mode"`
	Modules []*ModuleStatus `json:"modules"`
}

// ModuleStatus is the state of one module.
type ModuleStatus struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	// Applied are the applied migration versions (version 0, the bootstrap marker, is
	// not listed), ascending.
	Applied []*AppliedMigration `json:"applied"`
	// Pending are the migration files not applied, ascending.
	Pending []*PendingMigration `json:"pending"`
}

// JournalEvent is the latest journal event of a version.
type JournalEvent struct {
	Action      string    `json:"action"`
	EventAt     time.Time `json:"event_at"`
	AppliedBy   string    `json:"applied_by"`
	ToolVersion string    `json:"tool_version"`
	// RunID is the run that wrote the event ("" before the column, STATE_TABLES.md).
	RunID string `json:"run_id"`
	Error string `json:"error,omitempty"`
}

// AppliedMigration is an applied version with its latest event.
type AppliedMigration struct {
	Version int64        `json:"version"`
	File    string       `json:"file"`
	Event   JournalEvent `json:"event"`
	// Edited: the file changed after it was applied.
	Edited bool `json:"edited,omitempty"`
	// MissingFile: the version is recorded but the module has no file for it; Newer: the
	// version is newer than every file of the module (WithoutFile).
	MissingFile    bool `json:"missing_file,omitempty"`
	NewerThanFiles bool `json:"newer_than_files,omitempty"`
}

// PendingMigration is a migration file that is not applied, with the latest failed or
// rollback event when there is one.
type PendingMigration struct {
	Version int64         `json:"version"`
	Path    string        `json:"path"`
	Event   *JournalEvent `json:"event,omitempty"`
}

// Status reads the state of the selected modules. It is read-only, validates nothing
// and works on a database without state tables (Mode fresh).
func (e *Engine) Status(ctx context.Context, opts ...RunOption) (*Status, error) {
	r, err := e.begin(ctx, opts, unvalidated)
	if err != nil {
		return nil, err
	}
	snap, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := &Status{Mode: snap.mode}
	for _, name := range r.order {
		ms, err := r.moduleStatus(ctx, r.p.Module(name), snap)
		if err != nil {
			return nil, err
		}
		out.Modules = append(out.Modules, ms)
	}

	return out, nil
}

func (r *run) moduleStatus(ctx context.Context, m *Module, snap *snapshot) (*ModuleStatus, error) {
	ms := snap.journal.Module(m.Name)
	st := &ModuleStatus{Name: m.Name, Installed: ms.Installed()}
	files := make(map[int64]*Migration, len(m.Migrations))
	for _, mig := range m.Migrations {
		files[mig.Version] = mig
		if _, ok := ms.Applied(mig.Version); ok {
			continue
		}
		pm := &PendingMigration{Version: mig.Version, Path: mig.Path}
		if e, ok := ms.Latest[mig.Version]; ok {
			pm.Event = event(e)
		}
		st.Pending = append(st.Pending, pm)
	}
	missing := make(map[int64]WithoutFile)
	for _, w := range withoutFile(m, ms) {
		missing[w.Version] = w
	}
	for _, v := range ms.AppliedVersions() {
		e := ms.Latest[v]
		am := &AppliedMigration{Version: v, File: e.File, Event: *event(e)}
		if w, ok := missing[v]; ok {
			am.MissingFile, am.NewerThanFiles = true, w.NewerThanFiles
		} else {
			var err error
			if am.Edited, err = r.edited(ctx, m.Name, e, files[v]); err != nil {
				return nil, err
			}
		}
		st.Applied = append(st.Applied, am)
	}

	return st, nil
}

func event(e state.Event) *JournalEvent {
	return &JournalEvent{
		Action: string(e.Action), EventAt: e.EventAt, AppliedBy: e.AppliedBy, ToolVersion: e.ToolVersion,
		RunID: e.RunID, Error: e.Error,
	}
}
