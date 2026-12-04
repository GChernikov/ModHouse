// Package chsql holds small helpers over the ClickHouse driver shared by the packages
// that talk to the server (ddl, server, state): the error codes modhouse reacts to and
// reading a column into a set.
package chsql

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// ClickHouse error codes (src/Common/ErrorCodes.cpp).
const (
	TableAlreadyExists       = 57
	UnknownTable             = 60
	UnknownDatabase          = 81
	TimeoutExceeded          = 159
	AllConnectionTriesFailed = 279
	QueryWasCancelled        = 394
	AccessDenied             = 497
	AuthenticationFailed     = 516
	HaveDependentObjects     = 630
	KeeperException          = 999
)

// Unavailable reports whether err is an exception of the server about another server or
// Keeper it could not reach (ALL_CONNECTION_TRIES_FAILED, KEEPER_EXCEPTION): worth a
// retry, not a refusal of the statement.
func Unavailable(err error) bool {
	return Is(err, AllConnectionTriesFailed) || Is(err, KeeperException)
}

// Refused reports whether err is the server refusing a query: an exception of the
// server, not a failure to run it (the connection, the context done, a timeout or a
// cancel, another server or Keeper unreachable: Unavailable).
func Refused(ctx context.Context, err error) bool {
	var ex *clickhouse.Exception

	return ctx.Err() == nil && errors.As(err, &ex) && !Unavailable(err) &&
		ex.Code != TimeoutExceeded && ex.Code != QueryWasCancelled
}

// Exception returns the server exception of err when its code is code.
func Exception(err error, code int32) (*clickhouse.Exception, bool) {
	var ex *clickhouse.Exception
	if errors.As(err, &ex) && ex.Code == code {
		return ex, true
	}

	return nil, false
}

// Is reports whether err is a server exception with the code.
func Is(err error, code int32) bool {
	_, ok := Exception(err, code)

	return ok
}

// Querier runs a query: *sql.DB, *sql.Conn, *sql.Tx.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Set returns the values of the single String column of the rows of a query.
func Set(ctx context.Context, c Querier, query string, args ...any) (map[string]bool, error) {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names what it reads
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err //nolint:wrapcheck // the caller names what it reads
		}
		out[v] = true
	}

	return out, rows.Err() //nolint:wrapcheck // the caller names what it reads
}
