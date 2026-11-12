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

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Action is the kind of a journal event.
type Action string

const (
	Bootstrap Action = "bootstrap"
	Adopt     Action = "adopt"
	Executed  Action = "executed"
	Failed    Action = "failed"
	Rollback  Action = "rollback"
	Reapply   Action = "reapply"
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
}

const eventColumns = "module, version, action, file, checksum, content, error, duration_ms, applied_by, tool_version"

// Record inserts events in one statement through c (the store's database when nil).
// AppliedBy and ToolVersion default to the store configuration.
func (s *Store) Record(ctx context.Context, c Conn, events ...Event) error {
	if len(events) == 0 {
		return nil
	}
	if c == nil {
		c = s.db
	}
	rows := make([]string, len(events))
	args := make([]any, 0, len(events)*10)
	for i, e := range events {
		rows[i] = placeholders(10)
		args = append(args, e.Module, e.Version, string(e.Action), e.File, e.Checksum, e.Content, e.Error,
			uint64(max(e.Duration.Milliseconds(), 0)), cmp.Or(e.AppliedBy, s.cfg.AppliedBy),
			cmp.Or(e.ToolVersion, s.cfg.ToolVersion))
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES %s",
		sqlfile.QuoteName(s.cfg.Tables.Versions), eventColumns, strings.Join(rows, ", "))
	wctx, err := s.writeContext(ctx)
	if err != nil {
		return err
	}
	if _, err := c.ExecContext(wctx, q, args...); err != nil {
		return fmt.Errorf("record %s event of %s/%d: %w", events[0].Action, events[0].Module, events[0].Version, err)
	}

	return nil
}

// Journal is the versions journal, ordered by module, version and event time.
type Journal []Event

// Journal reads the journal of all modules without the content column.
func (s *Store) Journal(ctx context.Context) (Journal, error) {
	return s.journal(ctx, s.db, "")
}

// ModuleJournal reads the journal of one module through c.
func (s *Store) ModuleJournal(ctx context.Context, c Conn, module string) (*ModuleState, error) {
	j, err := s.journal(ctx, c, module)
	if err != nil {
		return nil, err
	}

	return j.Module(module), nil
}

func (s *Store) journal(ctx context.Context, c Conn, module string) (Journal, error) {
	q := "SELECT module, version, action, file, checksum, error, event_at, duration_ms, applied_by, tool_version" +
		" FROM " + sqlfile.QuoteName(s.cfg.Tables.Versions)
	var args []any
	if module != "" {
		q += " WHERE module = ?"
		args = append(args, module)
	}
	q += " ORDER BY module, version, event_at"
	rctx, err := s.readContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.QueryContext(rctx, q, args...)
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
			&e.AppliedBy, &e.ToolVersion); err != nil {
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

// errNoContent is returned by Content when the version has no applying event.
var errNoContent = errors.New("no applying event")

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
		return "", fmt.Errorf("%s/%d: %w", module, version, errNoContent)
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
