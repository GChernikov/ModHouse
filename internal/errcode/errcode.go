// Package errcode gives the errors of modhouse stable codes (docs/spec/CLI.md, "Error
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
// (exit code 1). A code is always one or the other.
var codes = map[string]bool{
	// The run could not do its work: exit code 1.
	"usage":                  false, // a flag, an argument or a command
	"config_invalid":         false, // modhouse.yaml, the environment, the variables
	"project_invalid":        false, // a file of the project modhouse cannot read
	"database_unavailable":   false, // no connection, or it broke outside a statement
	"server_setup":           false, // the server or cluster lacks what modhouse needs
	"sql_failed":             false, // the server refused a statement of the project
	"outcome_unknown":        false, // no answer to a sent statement: it may have run
	"interrupted":            false, // canceled: a signal or a deadline
	"lock_conflict":          false, // another run holds the lock
	"lock_lost":              false, // another run took the lock over
	"ddl_pending":            false, // unfinished distributed DDL of the database
	"unknown_module":         false,
	"git_ref_unknown":        false,
	"rollback_not_allowed":   false,
	"not_managed":            false, // no state tables
	"nothing_to_roll_back":   false,
	"not_applied":            false,
	"migration_file_missing": false,
	"not_adoptable":          false,
	"database_not_empty":     false,
	"base_ref_invalid":       false,
	"state_invalid":          false, // the journal lacks what the operation needs
	"http_failed":            false, // the HTTP interface of the tests
	"check_error":            false, // a step of modhouse check could not run
	"internal":               false, // a defect of modhouse or a misuse of a package
	// The run did its work and found a problem: exit code 2.
	"project_errors":      true, // project errors stop a change of the database
	"lint_failed":         true,
	"unmanaged_schema":    true,
	"migration_order":     true,
	"migration_edited":    true,
	"migration_unchanged": true,
	"no_down":             true,
	"adopt_refused":       true,
	"verify_failed":       true,
	"schema_differs":      true,
	"graph_invalid":       true,
	"refresh_refused":     true,
	"databases_differ":    true,
	"tests_failed":        true,
	"inconsistent":        true,
	"check_failed":        true,
	"down_roundtrip":      true,
}

// warnings are the codes of the warnings of a run (Warning).
var warnings = map[string]bool{
	"server_untested":          true, // a release of ClickHouse modhouse is not tested on
	"lock_other_major":         true, // schema.lock written by another major version
	"lock_taken_over":          true, // a stale lock of another run taken over
	"lock_heartbeat_failed":    true,
	"scratch_left_over":        true, // scratch databases of a killed run
	"object_graph":             true, // a reference the order works around
	"reference_unconfirmed":    true, // a reference the server does not confirm
	"probe_insert_failed":      true, // a table the graph probe cannot insert into
	"probe_no_views_log":       true, // the server keeps no system.query_views_log
	"probe_refresh_unfinished": true, // a refreshable view the probe could not prove
}

// Codes returns every code of an error, sorted.
func Codes() []string { return slices.Sorted(maps.Keys(codes)) }

// WarningCodes returns every code of a warning, sorted.
func WarningCodes() []string { return slices.Sorted(maps.Keys(warnings)) }

// Warning logs a warning of the run with its code (one of WarningCodes): the document of
// the run lists it in messages whatever the level of the log (docs/spec/CLI.md).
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
