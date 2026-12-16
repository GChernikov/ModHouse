package state

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Action is the kind of a journal event.
type Action string

const (
	Bootstrap Action = "bootstrap"
	Adopt     Action = "adopt"
	Executed  Action = "executed"
	Failed    Action = "failed"
	// Unknown: the answer of the server to a statement was lost after it was sent (a
	// broken connection, a cancel, a lost lock) or the server keeps running it
	// (TIMEOUT_EXCEEDED): the statement may have run. Pending, as after failed.
	Unknown  Action = "unknown"
	Rollback Action = "rollback"
	Reapply  Action = "reapply"
)

// applying are the actions after which a version counts as applied.
var applying = []Action{Bootstrap, Adopt, Executed, Reapply}

// Applies reports whether a version counts as applied after an event of this kind.
func (a Action) Applies() bool { return slices.Contains(applying, a) }

// Event is a row of the versions journal. Content is only loaded by Content.
type Event struct {
	Module      string
	Version     int64
	Action      Action
	File        string
	Checksum    string
	Content     string
	Error       string
	EventAt     time.Time
	Duration    time.Duration
	AppliedBy   string
	ToolVersion string
	// RunID is the run that wrote the event; Record defaults it to Config.Run. "" for an
	// event written before the column.
	RunID string
}

// eventColumns are the columns Record writes. Column alias (the names of a migration in
// a migrator used before modhouse, written by earlier releases) stays NULL.
const eventColumns = "module, version, action, file, checksum, content, error, duration_ms, applied_by, " +
	"tool_version, run_id"

// Record inserts events in one statement. AppliedBy, ToolVersion and RunID default to
// the store configuration. Under a lock that is lost it writes nothing (CheckLock): the
// run that took the lock over holds the journal; the events still reach Recorded.
func (s *Store) Record(ctx context.Context, events ...Event) error {
	if len(events) == 0 {
		return nil
	}
	if s.cfg.Recorded != nil {
		for _, e := range events {
			s.cfg.Recorded(e)
		}
	}
	if err := CheckLock(ctx); err != nil {
		return err
	}
	rows := make([]string, len(events))
	const n = 11 // eventColumns
	args := make([]any, 0, len(events)*n)
	for i, e := range events {
		rows[i] = placeholders(n)
		args = append(args, e.Module, e.Version, string(e.Action), e.File, e.Checksum, e.Content, e.Error,
			uint64(max(e.Duration.Milliseconds(), 0)), cmp.Or(e.AppliedBy, s.cfg.AppliedBy),
			cmp.Or(e.ToolVersion, s.cfg.ToolVersion), cmp.Or(e.RunID, s.cfg.Run))
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES %s",
		sqlfile.QuoteName(s.cfg.Tables.Versions), eventColumns, strings.Join(rows, ", "))
	ctx, cancel := recordContext(ctx)
	defer cancel()
	wctx, err := s.writeContext(ctx)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(wctx, q, args...); err != nil {
		return fmt.Errorf("record %s event of %s/%d: %w", events[0].Action, events[0].Module, events[0].Version, err)
	}

	return nil
}

// recordContext bounds a write of the journal; an event not written in time leaves the
// outcome unknown (runner). Under a lock, as long as the lock holds (CheckLock every
// recordPoll): a quorum insert waits for the slowest replica, which may lag for minutes
// while Keeper answers and the lock is safe; when Keeper does not answer, the lock stops
// holding after its TTL. Without a lock (a single server, no quorum), recordTimeout.
func recordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if l, ok := ctx.Value(lockKey{}).(*Lock); !ok || l.ttl <= 0 {
		return context.WithTimeout(ctx, recordTimeout)
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(recordPoll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if CheckLock(ctx) != nil {
					cancel()

					return
				}
			}
		}
	}()

	return ctx, cancel
}

const (
	recordTimeout = 30 * time.Second
	recordPoll    = time.Second
)

// Journal is the versions journal, ordered by module, version and event time.
type Journal []Event

// Journal reads the journal of all modules without the content column.
func (s *Store) Journal(ctx context.Context) (Journal, error) {
	q := "SELECT module, version, action, file, checksum, error, event_at, duration_ms, applied_by, tool_version, " +
		"run_id" +
		" FROM " + sqlfile.QuoteName(s.cfg.Tables.Versions) + " ORDER BY module, version, event_at"
	rctx, err := s.readContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(rctx, q)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", s.cfg.Tables.Versions, err)
	}
	defer rows.Close()

	var out Journal
	for rows.Next() {
		var (
			e      Event
			action string
			ms     uint64
		)
		if err := rows.Scan(&e.Module, &e.Version, &action, &e.File, &e.Checksum, &e.Error, &e.EventAt, &ms,
			&e.AppliedBy, &e.ToolVersion, &e.RunID); err != nil {
			return nil, fmt.Errorf("read %s: %w", s.cfg.Tables.Versions, err)
		}
		e.Action = Action(action)
		e.Duration = time.Duration(ms) * time.Millisecond
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", s.cfg.Tables.Versions, err)
	}
	// The ORDER BY is stable for distinct keys; keep the read order on equal times.
	slices.SortStableFunc(out, func(a, b Event) int {
		return cmp.Or(cmp.Compare(a.Module, b.Module), cmp.Compare(a.Version, b.Version), a.EventAt.Compare(b.EventAt))
	})

	return out, nil
}

// ErrNoContent is returned by Content when the version has no applying event.
var ErrNoContent = errcode.New("rollback_refused", "no applying event")

// Content returns the content of the latest applying event of a version: the file as
// it was applied, whose Down section rollback and reapply run.
func (s *Store) Content(ctx context.Context, module string, version int64) (string, error) {
	q := "SELECT content FROM " + sqlfile.QuoteName(s.cfg.Tables.Versions) +
		" WHERE module = ? AND version = ? AND has(?, action) ORDER BY event_at DESC LIMIT 1"
	rctx, err := s.readContext(ctx)
	if err != nil {
		return "", err
	}
	var content string
	actions := make([]string, len(applying))
	for i, a := range applying {
		actions[i] = string(a)
	}
	err = s.db.QueryRowContext(rctx, q, module, version, actions).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%s/%d: %w", module, version, ErrNoContent)
	}
	if err != nil {
		return "", fmt.Errorf("read content of %s/%d: %w", module, version, err)
	}

	return content, nil
}

// Modules returns the names of the modules in the journal.
func (j Journal) Modules() []string {
	var out []string
	for _, e := range j {
		if len(out) == 0 || out[len(out)-1] != e.Module {
			out = append(out, e.Module)
		}
	}

	return out
}

// Module derives the state of a module from the journal.
func (j Journal) Module(name string) *ModuleState {
	m := &ModuleState{Name: name, Latest: make(map[int64]Event)}
	for _, e := range j {
		if e.Module != name {
			continue
		}
		m.Latest[e.Version] = e // events are ordered by time per version
	}

	return m
}

// ModuleState is the state of a module derived from the journal.
type ModuleState struct {
	Name string
	// Latest is the latest event per version.
	Latest map[int64]Event
}

// AdoptedOnly reports whether the module was adopted and nothing happened to it since:
// its journal is the adopt event of version 0 alone.
func (m *ModuleState) AdoptedOnly() bool {
	e, ok := m.Latest[0]

	return ok && len(m.Latest) == 1 && e.Action == Adopt
}

// Adopting reports whether the module is not installed but has adopt events: an adopt
// that recorded migrations (an earlier release) was interrupted.
func (m *ModuleState) Adopting() bool {
	if m.Installed() {
		return false
	}
	for _, e := range m.Latest {
		if e.Action == Adopt {
			return true
		}
	}

	return false
}

// Installed reports whether version 0 is applied.
func (m *ModuleState) Installed() bool {
	_, ok := m.Applied(0)

	return ok
}

// Applied returns the latest event of a version when the version is applied.
func (m *ModuleState) Applied(version int64) (Event, bool) {
	e, ok := m.Latest[version]
	if !ok || !e.Action.Applies() {
		return Event{}, false
	}

	return e, true
}

// AppliedVersions returns the applied migration versions (without 0), ascending.
func (m *ModuleState) AppliedVersions() []int64 {
	var out []int64
	for v, e := range m.Latest {
		if v != 0 && e.Action.Applies() {
			out = append(out, v)
		}
	}
	slices.Sort(out)

	return out
}

// MaxApplied returns the highest applied migration version, 0 if none.
func (m *ModuleState) MaxApplied() int64 {
	vs := m.AppliedVersions()
	if len(vs) == 0 {
		return 0
	}

	return vs[len(vs)-1]
}
