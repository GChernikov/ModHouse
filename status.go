package modhouse

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/gchernikov/modhouse/internal/sqlfile"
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
	Pending     []*PendingMigration `json:"pending"`
	Repeatables []*RepeatableStatus `json:"repeatables"`
}

// JournalEvent is the latest journal event of a version.
type JournalEvent struct {
	Action      string    `json:"action"`
	EventAt     time.Time `json:"event_at"`
	AppliedBy   string    `json:"applied_by"`
	ToolVersion string    `json:"tool_version"`
	Error       string    `json:"error,omitempty"`
}

// AppliedMigration is an applied version with its latest event.
type AppliedMigration struct {
	Version int64        `json:"version"`
	File    string       `json:"file"`
	Event   JournalEvent `json:"event"`
	// Edited: the file changed after it was applied.
	Edited bool `json:"edited,omitempty"`
	// MissingFile: the version is recorded but the module has no file for it.
	MissingFile bool `json:"missing_file,omitempty"`
}

// PendingMigration is a migration file that is not applied, with the latest failed or
// rollback event when there is one.
type PendingMigration struct {
	Version int64         `json:"version"`
	Path    string        `json:"path"`
	Event   *JournalEvent `json:"event,omitempty"`
}

// RepeatableStatus compares the recorded checksum of a repeatable with its file.
type RepeatableStatus struct {
	Name             string `json:"name"`
	RecordedChecksum string `json:"recorded_checksum,omitempty"`
	FileChecksum     string `json:"file_checksum,omitempty"` // empty: the file no longer exists
}

// Changed reports whether Install would run the repeatable.
func (r *RepeatableStatus) Changed() bool {
	return r.FileChecksum != "" && r.FileChecksum != r.RecordedChecksum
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
		out.Modules = append(out.Modules, moduleStatus(r.p.Module(name), snap))
	}

	return out, nil
}

func moduleStatus(m *Module, snap *snapshot) *ModuleStatus {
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
	for _, v := range ms.AppliedVersions() {
		e := ms.Latest[v]
		am := &AppliedMigration{Version: v, File: e.File, Event: *event(e)}
		if mig, ok := files[v]; ok {
			am.Edited = e.Checksum != "" && e.Checksum != sqlfile.Checksum(mig.Content)
		} else {
			am.MissingFile = true
		}
		st.Applied = append(st.Applied, am)
	}

	reps := make(map[string]*RepeatableStatus)
	for k, sum := range snap.repeatables {
		if k.Module == m.Name {
			reps[k.Name] = &RepeatableStatus{Name: k.Name, RecordedChecksum: sum}
		}
	}
	for _, f := range m.Repeatables {
		rs := reps[f.Name()]
		if rs == nil {
			rs = &RepeatableStatus{Name: f.Name()}
			reps[f.Name()] = rs
		}
		rs.FileChecksum = sqlfile.Checksum(f.Content)
	}
	st.Repeatables = slices.SortedFunc(maps.Values(reps), func(a, b *RepeatableStatus) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return st
}

func event(e state.Event) *JournalEvent {
	return &JournalEvent{
		Action: string(e.Action), EventAt: e.EventAt, AppliedBy: e.AppliedBy, ToolVersion: e.ToolVersion,
		Error: e.Error,
	}
}
