package server

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/errcode"
)

type placed struct{ err error }

func (e placed) Error() string      { return e.err.Error() }
func (e placed) Unwrap() error      { return e.err }
func (placed) Place() errcode.Place { return errcode.Place{File: "m/1.sql", Statement: 2, Line: 7} }

// The code of an error: the code modhouse gave it, the outermost first, else by the cause
// from outside modhouse; every code is in the registry.
func TestCodeOf(t *testing.T) {
	coded := errcode.New("lock_lost", "lost")
	ex := &clickhouse.Exception{Code: 60, Message: "UNKNOWN_TABLE"}
	for err, want := range map[error]string{
		fmt.Errorf("x: %w", coded):                           "lock_lost",
		errcode.Wrap("database_unavailable", ex):             "database_unavailable",
		fmt.Errorf("x: %w", ex):                              "sql_failed",
		fmt.Errorf("x: %w", context.Canceled):                "interrupted",
		fmt.Errorf("x: %w", driver.ErrBadConn):               "database_unavailable",
		&net.OpError{Op: "dial", Err: errors.New("refused")}: "database_unavailable",
		errors.New("plain"):                                  "unexpected",
	} {
		if got := CodeOf(err); got != want || !slices.Contains(errcode.Codes(), got) {
			t.Errorf("%v: %s, want %s", err, got, want)
		}
	}
	if !IsFinding(fmt.Errorf("x: %w", errcode.New("verify_failed", "v"))) || IsFinding(coded) {
		t.Error("IsFinding")
	}
}

// Describe gives the code, the code of the exception of the server and the place.
func TestDescribe(t *testing.T) {
	d := Describe(fmt.Errorf("install: %w", placed{&clickhouse.Exception{Code: 115, Message: "unknown setting"}}))
	if d.Code != "sql_failed" || d.ClickHouseCode != 115 || d.Hint == "" || d.File != "m/1.sql" ||
		d.Statement != 2 || d.Line != 7 {
		t.Errorf("%+v", d)
	}
}
