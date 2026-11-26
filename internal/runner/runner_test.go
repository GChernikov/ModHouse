package runner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

func TestStatements(t *testing.T) {
	src := "-- +goose NO TRANSACTION\n-- lead\nSELECT 1 // x; y\n, 2; SELECT 'a;\nb'; # c;\n" +
		"-- +goose StatementBegin\nSELECT 'in; block'\n-- +goose StatementEnd\n" +
		"-- +goose Down\nSELECT 3 /* d;\n */\n"
	want := []statement{{"SELECT 1 // x; y\n, 2", 3}, {"SELECT 'a;\nb'", 4}, {"SELECT 'in; block'", 7}}
	if got := statements(src, sqlfile.Up); !reflect.DeepEqual(got, want) {
		t.Errorf("up:\n%+v\nwant\n%+v", got, want)
	}
	if got := statements(src, sqlfile.Down); !reflect.DeepEqual(got, []statement{{"SELECT 3", 10}}) {
		t.Errorf("down: %+v", got)
	}
	// Down only: Up has no statement.
	if got := statements("-- +goose Up\n-- nothing\n-- +goose Down\nSELECT 1;\n", sqlfile.Up); got != nil {
		t.Errorf("empty up: %+v", got)
	}
}

// badConnDriver answers every statement with driver.ErrBadConn, as clickhouse-go does
// for a connection broken after the statement was sent, and counts the statements.
type badConnDriver struct{ sent *atomic.Int32 }

func (d badConnDriver) Open(string) (driver.Conn, error) { return badConn(d), nil }

type badConn badConnDriver

func (badConn) Prepare(string) (driver.Stmt, error) { return nil, errors.ErrUnsupported }
func (badConn) Close() error                        { return nil }
func (badConn) Begin() (driver.Tx, error)           { return nil, errors.ErrUnsupported }

func (c badConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	c.sent.Add(1)

	return nil, driver.ErrBadConn
}

// A statement whose connection broke after it was sent is not sent again: it may have
// run, and database/sql retries driver.ErrBadConn on another connection of the pool.
func TestNoResendOnBrokenConnection(t *testing.T) {
	var sent atomic.Int32
	db := sql.OpenDB(connector{badConnDriver{&sent}})
	t.Cleanup(func() { _ = db.Close() })
	r := &Runner{DB: db, State: state.New(db, state.Config{Database: "db"})}
	err := r.Exec(t.Context(), Script{Name: "t.sql", SQL: "INSERT INTO t SELECT 1"})
	if !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("err = %v", err)
	}
	if n := sent.Load(); n != 1 {
		t.Errorf("the statement was sent %d times", n)
	}
	if code := errcode.Code(err); code != "outcome_unknown" {
		t.Errorf("code %q", code)
	}
}

// The journal records the outcome of a statement whose answer was lost as unknown, not
// failed; the event reaches Recorded also when its write fails.
func TestUnknownOutcomeRecorded(t *testing.T) {
	var sent atomic.Int32
	db := sql.OpenDB(connector{badConnDriver{&sent}})
	t.Cleanup(func() { _ = db.Close() })
	var got []state.Event
	st := state.New(db, state.Config{Database: "db", Recorded: func(e state.Event) { got = append(got, e) }})
	r := &Runner{DB: db, State: st}
	err := r.Up(t.Context(), Migration{Module: "core", Version: 1, File: "1_a.sql", SQL: "SELECT 1"}, state.Executed)
	if err == nil || len(got) != 1 || got[0].Action != state.Unknown || got[0].Module != "core" {
		t.Fatalf("err %v, events %+v", err, got)
	}
	if p := errcode.PlaceOf(err); p.Module != "core" || p.Version != 1 || p.Statement != 1 {
		t.Errorf("place %+v", p)
	}
}

// An exception of the server is a failure, except TIMEOUT_EXCEEDED: the server keeps
// running the task.
func TestUnknownOutcome(t *testing.T) {
	for err, want := range map[error]bool{
		&clickhouse.Exception{Code: 60}:               false,
		&clickhouse.Exception{Code: 159}:              true,
		&clickhouse.Exception{Code: 279}:              true,
		&clickhouse.Exception{Code: 394}:              true,
		&clickhouse.Exception{Code: 999}:              true,
		fmt.Errorf("x: %w", context.Canceled):         true,
		fmt.Errorf("x: %w", context.DeadlineExceeded): true,
		driver.ErrBadConn:                             true,
	} {
		if got := unknownOutcome(err); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
}

type connector struct{ d badConnDriver }

func (c connector) Connect(context.Context) (driver.Conn, error) { return c.d.Open("") }
func (c connector) Driver() driver.Driver                        { return c.d }

func TestSourceText(t *testing.T) {
	source := "CREATE TABLE t (p String DEFAULT '${P}') ENGINE = Memory;\nSELECT '${Q}'"
	sql := "CREATE TABLE t (p String DEFAULT 's3cr3t') ENGINE = Memory;\nSELECT 'a'"
	shown := statements(source, sqlfile.Up)
	n := len(statements(sql, sqlfile.Up))
	if got := sourceText(shown, n, 0); got != "CREATE TABLE t (p String DEFAULT '${P}') ENGINE = Memory" {
		t.Errorf("got %s", got)
	}
	// A value with a ; outside a literal splits the substituted SQL differently.
	if got := sourceText(shown, n+1, 1); !strings.HasPrefix(got, "<not shown") {
		t.Errorf("split differs: %s", got)
	}
}
