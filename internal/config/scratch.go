package config

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/testenv"
)

// ErrNotTestEnvironment is returned by ScratchDatabases without test_environment: true.
var ErrNotTestEnvironment = testenv.ErrNotTestEnvironment

// ScratchDatabases returns the factory of the scratch databases of the project (schema
// refresh, check consistency, modhouse check): empty databases named
// modhouse_scratch_<UTC time>_<random>, created through an admin connection (ON CLUSTER
// in cluster topology), connected with the connection of the project and dropped by the
// function returned with each, also after its context is canceled. Only on a test
// environment (ErrNotTestEnvironment): a scratch database with external-engine tables
// connects to their brokers. The second function closes the admin connection; log,
// when set, names every database created and warns of the scratch databases a killed
// run left over (testenv.Leftovers).
func (c *Config) ScratchDatabases(ctx context.Context, log *slog.Logger) (engine.NewDatabase, func() error, error) {
	if !c.TestEnvironment {
		return nil, nil, ErrNotTestEnvironment
	}
	admin, err := c.Connection.Open(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	t := c.topology()
	env := &testenv.Env{
		Cluster: t.Cluster, Replicated: t.Replicated, Admin: admin, Open: c.Connection.Open, Logger: log,
	}
	if log != nil {
		if left, err := env.Leftovers(ctx); err != nil {
			log.DebugContext(ctx, "scratch databases left over not read", "error", err)
		} else if len(left) > 0 {
			errcode.Warning(ctx, log, "scratch_left_over",
				"scratch databases left over by a run that was killed: drop them with DROP "+
					"DATABASE when no run uses them", "databases", strings.Join(left, ", "))
		}
	}

	return func(ctx context.Context) (*sql.DB, func() error, error) {
		s, err := env.Create(ctx)
		if err != nil {
			return nil, nil, err
		}

		return s.DB, s.Close, nil
	}, admin.Close, nil
}
