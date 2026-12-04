// Package errcode gives the errors of modhouse stable codes (docs/spec/OUTPUT.md, "Error
// codes"): a program that runs modhouse tells the causes apart by the code alone, and the
// exit code follows from it. A sentinel error is created with New; an error type has a
// method Code; the registry Codes lists every code and whether it is a finding.
package errcode

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
)

// codes maps every code to whether it is a finding (exit code 2) rather than an error
// (exit code 1). The groups follow what a program that runs modhouse does about it.
var codes = map[string]bool{
	// Fix the invocation or the environment.
	"usage":           false, // a flag, an argument, a command, a module
	"config_invalid":  false, // modhouse.yaml, the environment, the variables, the credentials
	"git_ref_unknown": false, // --base-ref names no ref: in CI, fetch the base branch
	// Fix the project.
	"project_invalid": false, // a file modhouse cannot read
	"project_errors":  true,  // project errors stop a change of the database
	// Wait and run again.
	"database_unavailable": false,
	"lock_conflict":        false, // another run holds the lock
	"lock_lost":            false, // another run took the lock over
	"ddl_pending":          false, // unfinished distributed DDL of the database
	"interrupted":          false, // a signal or a deadline
	// Find out first: the statement may have run.
	"outcome_unknown": false,
	// Find out first: another run failed on a migration this run waited to run.
	"failed_meanwhile": false,
	// The server or its administrator.
	"server_setup": false, // the server or the cluster lacks what modhouse needs
	"sql_failed":   false, // the server refused a statement
	// A decision about the state of the database.
	"unmanaged_schema":    true,
	"migration_order":     true,
	"migration_edited":    true,
	"migration_unchanged": true,
	"schema_differs":      true,
	"adopt_refused":       true,
	"rollback_refused":    false, // not allowed here, nothing applied, no file or content
	"no_down":             true,
	"target_refused":      false, // install --to: a fresh database, a module not installed or past it
	"graph_invalid":       true,
	"refresh_refused":     true,
	// The verdict of a command.
	"lint_failed":      true,
	"verify_failed":    true,
	"tests_failed":     true,
	"inconsistent":     true,
	"databases_differ": true,
	// Not classified: a cause from outside modhouse (files, git) or a defect.
	"unexpected": false,
}

// warnings are the codes of the warnings of a run: of the log (Warning) and of a result.
var warnings = map[string]bool{
	"server_untested":          true, // a release of ClickHouse modhouse is not tested on
	"lock_other_major":         true, // schema.lock written by another major version
	"lock_taken_over":          true, // a stale lock of another run taken over
	"lock_heartbeat_failed":    true,
	"lock_release_failed":      true, // the lock left behind, taken over after its TTL
	"scratch_left_over":        true, // scratch databases of a killed run
	"graph_workaround":         true, // a reference the order works around
	"reference_unconfirmed":    true, // a reference the server does not confirm
	"probe_insert_failed":      true, // a table the graph probe cannot insert into
	"probe_no_views_log":       true, // the server keeps no system.query_views_log
	"probe_refresh_unfinished": true, // a refreshable view the probe could not prove
	"probe_reads_skipped":      true, // a view whose reads the probe cannot describe (hidden arguments)
	"dump_hidden_view_args":    true, // a dumped file passes '[HIDDEN]' to a parameterised view (26.11+)
	"hidden_view_args":         true, // arguments of parameterised views not compared: the server hides them (26.11+)
	"replica_inactive":         true, // an inactive replica of a Replicated database, not waited for
	"engine_not_replicated":    true, // tables of an engine that does not replicate, in a Replicated database
	// Facts of a result, not of the log.
	"applied_newer_than_files": true, // an applied version without a file, newer than every file
	"applied_file_missing":     true, // an applied version without a file, older than one
	"partly_verified":          true, // install --to left migrations: missing objects not checked
}

// Codes returns every code of an error, sorted: the tests of completeness check every
// error and message of the code against it.
func Codes() []string { return slices.Sorted(maps.Keys(codes)) }

// WarningCodes returns every code of a warning, sorted (for the tests of completeness).
func WarningCodes() []string { return slices.Sorted(maps.Keys(warnings)) }

// Warning logs a warning of the run with its code (one of WarningCodes): the document of
// the run lists it in messages whatever the level of the log (docs/spec/OUTPUT.md).
func Warning(ctx context.Context, log *slog.Logger, code, msg string, args ...any) {
	log.WarnContext(ctx, msg, append([]any{"code", code}, args...)...) //nolint:forbidigo // the one place
}

// IsFinding reports whether code is a finding (exit code 2).
func IsFinding(code string) bool { return codes[code] }

// Error is a sentinel error with a code.
type Error struct {
	code, msg string
}

// New returns a sentinel error with the code (one of Codes).
func New(code, msg string) *Error { return &Error{code: code, msg: msg} }

func (e *Error) Error() string { return e.msg }

// Code is the code of the error.
func (e *Error) Code() string { return e.code }

// Wrap gives err the code; the text stays the text of err.
func Wrap(code string, err error) error { return &wrapped{code: code, err: err} }

type wrapped struct {
	code string
	err  error
}

func (e *wrapped) Error() string { return e.err.Error() }

func (e *wrapped) Unwrap() error { return e.err }

func (e *wrapped) Code() string { return e.code }

// Code returns the code of the outermost error of the chain of err that has one, "" when
// none has.
func Code(err error) string {
	var c interface{ Code() string }
	if errors.As(err, &c) {
		return c.Code()
	}

	return ""
}

// Place is where an error happened, as far as it is known.
type Place struct {
	Module    string `json:"module,omitempty"`
	Version   int64  `json:"version,omitempty"`
	File      string `json:"file,omitempty"`
	Statement int    `json:"statement,omitempty"` // index from 1 in its section
	Line      int    `json:"line,omitempty"`
}

// PlaceOf returns the place of the outermost error of the chain of err that has one.
func PlaceOf(err error) Place {
	var p interface{ Place() Place }
	if errors.As(err, &p) {
		return p.Place()
	}

	return Place{}
}
