package ddl

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Execer runs a statement.
type Execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// codeHaveDependentObjects is ClickHouse's HAVE_DEPENDENT_OBJECTS.
const codeHaveDependentObjects = 630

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

func (e *UnprovedOrderError) Unwrap() error { return e.Err }

// Dropped is an object DropInOrder drops: its name and kind.
type Dropped struct{ Name, Kind string }

// DropInOrder drops the objects one by one in the order given, each with
// check_referential_table_dependencies = 1 (and the settings): the server refuses to
// drop an object while a view, a materialized view or a dictionary of the database
// depends on it, so objects dropped in the reverse of an order of creation prove that
// order (docs/research/SOURCE_INSIGHTS.md, "proof of order"). onCluster is " ON CLUSTER
// '…'" or "". Not SYNC: the refusal comes without it, and nothing is created again
// under the names; a SYNC drop of a view a stream fires waits until the stream's read
// ends (14 s for a Kafka table without a broker).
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
		if o.Kind == project.KindDict {
			what = "DICTIONARY"
		}
		q := "DROP " + what + " IF EXISTS " + sqlfile.QuoteName(o.Name) + onCluster
		_, err := c.ExecContext(ctx, q)
		var ex *clickhouse.Exception
		switch {
		case err == nil:
		case errors.As(err, &ex) && ex.Code == codeHaveDependentObjects:
			return &UnprovedOrderError{Object: o.Name, Err: err}
		default:
			return fmt.Errorf("drop %s: %w", o.Name, err)
		}
	}

	return nil
}
