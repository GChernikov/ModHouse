package runner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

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
