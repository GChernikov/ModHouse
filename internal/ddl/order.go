package ddl

import (
	"context"
	"database/sql"
	"fmt"
	"maps"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Execer runs a statement.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// UnprovedOrderError is returned by DropInOrder when the server refuses to drop an
// object that another one still depends on: the order lacks an edge.
type UnprovedOrderError struct {
	Object string
	Err    error
}

func (e *UnprovedOrderError) Error() string {
	return fmt.Sprintf("the order of schema.lock is not proved: %s is dropped before an object that depends on "+
		"it: %v", e.Object, e.Err)
}

// Code is the code of the error (errcode).
func (*UnprovedOrderError) Code() string { return "unexpected" }

func (e *UnprovedOrderError) Unwrap() error { return e.Err }

// Dropped is an object DropInOrder drops: its name and kind.
type Dropped struct{ Name, Kind string }

// DropInOrder drops the objects one by one in the order given, each with
// check_referential_table_dependencies = 1 (and the settings): the server refuses to
// drop an object while a view, a materialized view or a dictionary of the database
// depends on it, so objects dropped in the reverse of an order of creation prove that
// order (docs/research/SERVER_FACTS.md, "What the source says about the catalog").
// onCluster is " ON CLUSTER '…'" or "". Not SYNC: the refusal comes without it, and
// nothing is created again under the names; a SYNC drop of a view a stream fires waits
// until the stream's read ends (14 s for a Kafka table without a broker).
func DropInOrder(ctx context.Context, c Execer, objects []Dropped, onCluster string,
	settings clickhouse.Settings,
) error {
	s := make(clickhouse.Settings, len(settings)+1)
	maps.Copy(s, settings)
	s["check_referential_table_dependencies"] = 1
	s["database_atomic_wait_for_drop_and_detach_synchronously"] = 0
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(s))
	for _, o := range objects {
		what := "TABLE"
		if o.Kind == kind.Dict {
			what = "DICTIONARY"
		}
		q := "DROP " + what + " IF EXISTS " + sqlfile.QuoteName(o.Name) + onCluster
		_, err := c.ExecContext(ctx, q)
		switch {
		case err == nil:
		case chsql.Is(err, chsql.HaveDependentObjects):
			return &UnprovedOrderError{Object: o.Name, Err: err}
		default:
			return fmt.Errorf("drop %s: %w", o.Name, err)
		}
	}

	return nil
}
