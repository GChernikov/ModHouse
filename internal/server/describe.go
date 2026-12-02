package server

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// ErrorInfo is an error as a program reads it (docs/spec/OUTPUT.md, "Error codes"): its
// code, its text, the hint of the code of the server, and where it happened.
type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// ClickHouseCode is the code of the exception of the server in the chain of the error.
	ClickHouseCode int32 `json:"clickhouse_code,omitempty"` //nolint:tagliatelle // one word, as in the spec
	errcode.Place
}

// Describe returns err as a program reads it. The message is the text of err, which
// hides the values of variables (runner); the exception of the server gives only its
// code.
func Describe(err error) *ErrorInfo {
	d := &ErrorInfo{Code: CodeOf(err), Message: err.Error(), Hint: Explain(err), Place: errcode.PlaceOf(err)}
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		d.ClickHouseCode = ex.Code
	}

	return d
}

// CodeOf returns the code of err: the code modhouse gave it (errcode), else by the cause
// from outside modhouse: an exception of the server, a cancel, a broken connection;
// "unexpected" for anything else.
func CodeOf(err error) string {
	if c := errcode.Code(err); c != "" {
		return c
	}
	var (
		ex   *clickhouse.Exception
		nerr net.Error
	)
	switch {
	case chsql.Unavailable(err):
		return "database_unavailable"
	case errors.As(err, &ex):
		return "sql_failed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "interrupted"
	case errors.Is(err, driver.ErrBadConn), errors.Is(err, io.EOF), errors.As(err, &nerr):
		return "database_unavailable"
	}

	return "unexpected"
}

// IsFinding reports whether err is a finding (exit code 2) rather than an error.
func IsFinding(err error) bool { return errcode.IsFinding(CodeOf(err)) }
