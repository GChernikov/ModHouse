package modhousetest

import (
	"context"
	"database/sql"

	"github.com/gchernikov/modhouse/internal/testenv"
)

// ScratchDatabases returns a NewDatabase that creates databases named
// modhouse_scratch_<random> through admin (ON CLUSTER cluster unless cluster is empty)
// and connects to them with open. The database is dropped with its own timeout, also
// after the context is canceled. Use it only against a test environment: scratch
// databases with external-engine tables connect to their brokers.
func ScratchDatabases(admin *sql.DB, cluster string,
	open func(ctx context.Context, database string) (*sql.DB, error),
) NewDatabase {
	env := &testenv.Env{Allowed: true, Cluster: cluster, Admin: admin, Open: open}

	return func(ctx context.Context) (*sql.DB, func() error, error) {
		s, err := env.Create(ctx)
		if err != nil {
			return nil, nil, err
		}

		return s.DB, s.Close, nil
	}
}
