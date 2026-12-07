// Package runner executes SQL files statement by statement (docs/DESIGN.md, "Migration
// engine"): the statements of the lexer (sqlfile.Statements), one ExecContext each.
// Migrations record their outcome in the event journal (internal/state); schema files
// are only executed.
//
// SQL given to this package is already prepared (sqlfile.Prepare): variables
// substituted, no SET (rule no_set). Every statement gets the settings of the Runner and
// a log_comment marker with the run, the file and the statement (state.Store.Marker).
package runner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// Runner executes SQL files.
type Runner struct {
	DB    *sql.DB
	State *state.Store
	// Settings are set on every statement of user SQL (state.DDLSettings plus the
	// apply settings of the run).
	Settings clickhouse.Settings
	// Logger receives every executed statement at debug level, as written in the source
	// (placeholders, no values).
	Logger *slog.Logger
	// Redact hides the values of variables in the errors of the server
	// (sqlfile.Redactor); nil returns them as they are.
	Redact *sqlfile.Redactor
    // Research-only observer. Receives the same connection, after successful
    // execution, and the original statement text (not expanded SQL).
    AfterStatement func(context.Context,*sql.Conn,string,int,string,sqlfile.Section)error
}

// Script is a prepared SQL file.
type Script struct {
	Name   string // for messages, e.g. the file path
	SQL    string
	Source string // the raw file, for the log
}

// Exec runs the Up section of a script without recording it (schema files).
func (r *Runner) Exec(ctx context.Context, s Script) error {
	if err := r.exec(ctx, s.Name, s.SQL, s.Source, sqlfile.Up, ""); err != nil {
		return fmt.Errorf("%s: %w", s.Name, err)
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

// Up executes the Up section of m and records an event of the given action (executed or
// reapply) with the content; on failure a failed event is recorded and the error
// returned.
func (r *Runner) Up(ctx context.Context, m Migration, action state.Action) error {
	return r.run(ctx, m, sqlfile.Up, action)
}

// Down executes the Down section of m (the content as applied) and records a rollback
// event. On failure a failed event is recorded.
func (r *Runner) Down(ctx context.Context, m Migration) error {
	return r.run(ctx, m, sqlfile.Down, state.Rollback)
}

func (r *Runner) run(ctx context.Context, m Migration, section sqlfile.Section, action state.Action) error {
	name := m.Path
	if name == "" {
		name = m.File
	}
	start := time.Now()
	ev := state.Event{
		Module: m.Module, Version: m.Version, Action: action, File: m.File, Checksum: m.Checksum,
		Alias: sqlfile.AliasValue(m.Content),
	}
	err := r.exec(ctx, name, m.SQL, m.Content, section, sectionNames[section])
	var serr *StatementError
	if errors.As(err, &serr) {
		serr.At.Module, serr.At.Version = m.Module, m.Version
	}
	if err == nil {
		if action != state.Rollback {
			ev.Content = m.Content
		}
		ev.Duration = time.Since(start)
		rerr := r.State.Record(ctx, ev)
		if rerr == nil {
			return nil
		}
		// The statements ran and the journal did not take their event: the migration stays
		// pending and runs again from its first statement, as after a lost answer.
		ev.Content = ""
		err = errcode.Wrap("outcome_unknown",
			fmt.Errorf("the statements ran, their event is not in the journal: %w", rerr))
	}
	msg := err.Error()
	if section == sqlfile.Down {
		msg = "down: " + msg
	}
	// Best effort: the connection may be gone (then the outcome is unknown and the
	// migration stays pending without a failed event).
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	ev.Action, ev.Error, ev.Duration = state.Failed, msg, time.Since(start)
	if errcode.Code(err) == "outcome_unknown" {
		ev.Action = state.Unknown
	}
	if rerr := r.State.Record(rctx, ev); rerr != nil && !errors.Is(err, rerr) { // a lost lock: said once
		return errors.Join(fmt.Errorf("%s: %w", m.File, err), rerr)
	}

	return fmt.Errorf("%s: %w", m.File, err)
}

// sectionNames are the sections of a migration in the marker of its statements.
var sectionNames = map[sqlfile.Section]string{sqlfile.Up: "up", sqlfile.Down: "down"}

// exec runs the statements of a section of prepared SQL in order, on a connection of
// their own: on a connection broken after a statement was sent, clickhouse-go answers
// driver.ErrBadConn, and database/sql sends the statement again on another connection
// of the pool (DB.ExecContext), while sql.Conn returns the error. The error names the
// failed statement: its index and line. Each statement carries its marker (label is the
// section of a migration, "" for a schema file); the log shows it as written in the
// source.
func (r *Runner) exec(ctx context.Context, name, src, source string, section sqlfile.Section, label string) error {
	stmts := statements(src, section)
	if len(stmts) == 0 {
		return nil
	}
	shown := statements(source, section)
    if r.AfterStatement!=nil && len(shown)!=len(stmts){return fmt.Errorf("cannot observe mismatched source and prepared statements")}
	conn, err := r.DB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	for i, s := range stmts {
		if err := ctx.Err(); err != nil {
			return err //nolint:wrapcheck // the cause of the stop
		}
		if err := state.CheckLock(ctx); err != nil {
			return err //nolint:wrapcheck // the cause of the stop
		}
		if r.Logger != nil {
			r.Logger.DebugContext(ctx, "statement", "file", name, "index", i+1, "line", s.line,
				"sql", sourceText(shown, len(stmts), i))
		}
		if _, err := conn.ExecContext(r.context(ctx, name, label, i+1), s.text); err != nil {
			serr := &StatementError{
				At:    errcode.Place{File: name, Statement: i + 1, Line: s.line},
				Count: len(stmts), Err: r.Redact.Wrap(err),
			}
			if unknownOutcome(err) {
				return errcode.Wrap("outcome_unknown", serr)
			}

			return serr
		}
        if r.AfterStatement!=nil{
            if err:=r.AfterStatement(ctx,conn,name,i+1,source,section);err!=nil{
                return errcode.Wrap("outcome_unknown",fmt.Errorf("statement executed, observer failed: %w",r.Redact.Wrap(err)))
            }
        }
	}

	return nil
}

// unknownOutcome reports whether the error of a statement sent to the server leaves its
// outcome unknown (docs/spec/STATE_TABLES.md, "Unknown outcome"): no answer (a broken
// connection, which clickhouse-go answers with driver.ErrBadConn; a cancel or a deadline,
// a lost lock among them), or an exception after which the server may keep running the
// task (distributed DDL, a mutation) or may have run part of it: TIMEOUT_EXCEEDED, 394
// (KILL QUERY of the statement), KEEPER_EXCEPTION (the queue of distributed DDL or a
// replicated table lost Keeper), ALL_CONNECTION_TRIES_FAILED (another server out of
// reach: a part may have reached the others). Any other exception of the server is a
// failure.
func unknownOutcome(err error) bool {
	var nerr net.Error

	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.As(err, &nerr) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		chsql.Is(err, chsql.TimeoutExceeded) || chsql.Is(err, chsql.QueryWasCancelled) || chsql.Unavailable(err)
}

// StatementError is the failure of a statement of a file: where it is and why.
type StatementError struct {
	At    errcode.Place // the module and the version for a migration
	Count int           // statements in the section
	Err   error
}

func (e *StatementError) Error() string {
	return fmt.Sprintf("statement %d of %d (line %d): %v", e.At.Statement, e.Count, e.At.Line, e.Err)
}

func (e *StatementError) Unwrap() error { return e.Err }

// Place is where the statement is (errcode.PlaceOf).
func (e *StatementError) Place() errcode.Place { return e.At }

// sourceText is the text of statement i as written in the source: a value with a ; or
// a quote can split the substituted SQL differently, and then no statement is shown.
func sourceText(shown []statement, n, i int) string {
	if len(shown) != n {
		return "<not shown: the statements of the source and of the substituted SQL differ>"
	}

	return shown[i].text
}

type statement struct {
	text string
	line int
}

// statements returns the statements of a section (sqlfile.Statements), each as the
// source text from its first to its last token: comments inside a statement are kept,
// those between statements and the ; left out.
func statements(src string, section sqlfile.Section) []statement {
	var out []statement
	for _, s := range sqlfile.Statements(src) {
		if s.Section == section {
			first, last := s.Tokens[0], s.Tokens[len(s.Tokens)-1]
			out = append(out, statement{text: src[first.Off:last.End], line: s.Line})
		}
	}

	return out
}

// context carries the settings of statement i (from 1) of the section label of file
// name.
func (r *Runner) context(ctx context.Context, name, label string, i int) context.Context {
	settings := make(clickhouse.Settings, len(r.Settings)+1)
	maps.Copy(settings, r.Settings)
	settings[state.CommentSetting] = r.State.Marker(name, label, i)

	return clickhouse.Context(ctx, clickhouse.WithSettings(settings))
}
