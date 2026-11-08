// Package goose executes SQL files with pressly/goose (docs/DESIGN.md, "Migration
// engine"): one goose Provider per run with a modhouse database.Store over the event
// journal (internal/state). Schema files and repeatables run with versioning disabled.
//
// SQL given to this package is already prepared (sqlfile.Prepare): variables
// substituted, goose header present, statements terminated, no SET (rule no_set).
// Every statement gets the settings of the Runner and a log_comment marker with the
// file (state.Marker).
package goose

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"testing/fstest"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"

	"github.com/gchernikov/modhouse/internal/state"
)

// Runner executes SQL files.
type Runner struct {
	DB    *sql.DB
	State *state.Store
	// Settings are set on every statement of user SQL (state.DDLSettings plus the
	// apply settings of the run).
	Settings clickhouse.Settings
	// Database is recorded with the file in the log_comment of every statement.
	Database string
	// Logger receives goose's records, including every executed statement, at debug level.
	Logger *slog.Logger
}

// Script is a prepared SQL file.
type Script struct {
	Name string // for messages, e.g. the file path
	SQL  string
}

// Exec runs the Up section of a script without versioning (schema files, repeatables).
func (r *Runner) Exec(ctx context.Context, s Script) error {
	p, err := r.provider(fstest.MapFS{"1_script.sql": {Data: []byte(blocks(s.SQL))}}, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", s.Name, err)
	}
	if _, err := p.ApplyVersion(r.context(ctx, s.Name), 1, true); err != nil {
		return fmt.Errorf("%s: %w", s.Name, cause(err))
	}

	return nil
}

// Migration is a versioned migration of a module.
type Migration struct {
	Module   string
	Version  int64
	File     string // file name, e.g. 20260309114700_add_col.sql
	Content  string // raw content, recorded in the journal
	Checksum string // of Content
	SQL      string // prepared Content
	Path     string // for log_comment; File when empty
}

// Up executes the Up section of m. goose records the success through the store as an
// event of the given action (executed or reapply); on failure a failed event is
// recorded and the error returned.
func (r *Runner) Up(ctx context.Context, m Migration, action state.Action) error {
	return r.run(ctx, m, true, action)
}

// Down executes the Down section of m (the content as applied); goose records a
// rollback event through the store. On failure a failed event is recorded.
func (r *Runner) Down(ctx context.Context, m Migration) error {
	return r.run(ctx, m, false, state.Rollback)
}

func (r *Runner) run(ctx context.Context, m Migration, up bool, action state.Action) error {
	name := m.Path
	if name == "" {
		name = m.File
	}
	store := &journalStore{state: r.State, m: m, action: action, start: time.Now()}
	p, err := r.provider(fstest.MapFS{m.File: {Data: []byte(blocks(m.SQL))}}, store)
	if err == nil {
		_, err = p.ApplyVersion(r.context(ctx, name), m.Version, up)
	}
	if err == nil {
		return nil
	}
	err = cause(err)
	msg := err.Error()
	if !up {
		msg = "down: " + msg
	}
	// Best effort: the connection may be gone (then the outcome is unknown and the
	// migration stays pending without a failed event).
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	failed := state.Event{
		Module: m.Module, Version: m.Version, Action: state.Failed, File: m.File, Checksum: m.Checksum,
		Error: msg, Duration: time.Since(store.start),
	}
	if rerr := r.State.Record(rctx, nil, failed); rerr != nil {
		return errors.Join(fmt.Errorf("%s: %w", m.File, err), rerr)
	}

	return fmt.Errorf("%s: %w", m.File, err)
}

func (r *Runner) provider(fsys fstest.MapFS, store database.Store) (*goose.Provider, error) {
	logger := r.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	opts := []goose.ProviderOption{
		goose.WithDisableGlobalRegistry(true),
		goose.WithIsolateDDL(true), // ClickHouse has no transactions
		goose.WithVerbose(true),
		goose.WithSlog(slog.New(debugHandler{logger.Handler()})),
	}
	dialect := goose.DialectCustom
	if store == nil {
		dialect = goose.DialectClickHouse
		opts = append(opts, goose.WithDisableVersioning(true))
	} else {
		opts = append(opts, goose.WithStore(store))
	}
	p, err := goose.NewProvider(dialect, r.DB, fsys, opts...)
	if err != nil {
		return nil, fmt.Errorf("create goose provider: %w", err)
	}

	return p, nil
}

// context carries the settings of the statements of file name.
func (r *Runner) context(ctx context.Context, name string) context.Context {
	settings := make(clickhouse.Settings, len(r.Settings)+1)
	maps.Copy(settings, r.Settings)
	settings[state.CommentSetting] = state.Marker(r.Database, name)

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings))
}

// cause unwraps goose's PartialError to the error of the failed statement.
func cause(err error) error {
	var pe *goose.PartialError
	if errors.As(err, &pe) && pe.Err != nil {
		return pe.Err
	}

	return err
}

// journalStore is the goose database.Store of one migration of one module over the
// event journal: Insert records the given action, Delete a rollback; reads derive the
// state from the latest event per version.
type journalStore struct {
	state  *state.Store
	m      Migration
	action state.Action
	start  time.Time
}

var _ database.StoreExtender = (*journalStore)(nil)

func (s *journalStore) Tablename() string { return s.state.Tables().Versions }

// CreateVersionTable is a no-op: the state tables are created by the engine.
func (s *journalStore) CreateVersionTable(context.Context, database.DBTxConn) error { return nil }

// TableExists is always true for the same reason.
func (s *journalStore) TableExists(context.Context, database.DBTxConn) (bool, error) {
	return true, nil
}

func (s *journalStore) Insert(ctx context.Context, db database.DBTxConn, req database.InsertRequest) error {
	ev := s.event(req.Version, s.action)
	ev.Content = s.m.Content

	return s.state.Record(ctx, db, ev)
}

func (s *journalStore) Delete(ctx context.Context, db database.DBTxConn, version int64) error {
	return s.state.Record(ctx, db, s.event(version, state.Rollback))
}

func (s *journalStore) event(version int64, action state.Action) state.Event {
	return state.Event{
		Module: s.m.Module, Version: version, Action: action, File: s.m.File, Checksum: s.m.Checksum,
		Duration: time.Since(s.start),
	}
}

func (s *journalStore) GetMigration(
	ctx context.Context, db database.DBTxConn, version int64,
) (*database.GetMigrationResult, error) {
	ms, err := s.state.ModuleJournal(ctx, db, s.m.Module)
	if err != nil {
		return nil, err
	}
	e, ok := ms.Applied(version)
	if !ok {
		return nil, database.ErrVersionNotFound
	}

	return &database.GetMigrationResult{Timestamp: e.EventAt, IsApplied: true}, nil
}

func (s *journalStore) GetLatestVersion(ctx context.Context, db database.DBTxConn) (int64, error) {
	ms, err := s.state.ModuleJournal(ctx, db, s.m.Module)
	if err != nil {
		return 0, err
	}
	if !ms.Installed() && len(ms.AppliedVersions()) == 0 {
		return 0, database.ErrVersionNotFound
	}

	return ms.MaxApplied(), nil
}

func (s *journalStore) ListMigrations(
	ctx context.Context, db database.DBTxConn,
) ([]*database.ListMigrationsResult, error) {
	ms, err := s.state.ModuleJournal(ctx, db, s.m.Module)
	if err != nil {
		return nil, err
	}
	versions := ms.AppliedVersions()
	out := make([]*database.ListMigrationsResult, 0, len(versions)+1)
	for i := len(versions) - 1; i >= 0; i-- {
		out = append(out, &database.ListMigrationsResult{Version: versions[i], IsApplied: true})
	}
	if ms.Installed() {
		out = append(out, &database.ListMigrationsResult{Version: 0, IsApplied: true})
	}

	return out, nil
}

// debugHandler logs every record at debug level.
type debugHandler struct{ h slog.Handler }

func (d debugHandler) Enabled(ctx context.Context, _ slog.Level) bool {
	return d.h.Enabled(ctx, slog.LevelDebug)
}

func (d debugHandler) Handle(ctx context.Context, r slog.Record) error {
	r.Level = slog.LevelDebug

	return d.h.Handle(ctx, r)
}

func (d debugHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return debugHandler{d.h.WithAttrs(attrs)}
}

func (d debugHandler) WithGroup(name string) slog.Handler { return debugHandler{d.h.WithGroup(name)} }
