package modtest

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// MigrationTests run the tests of migrations, tests/migrations/<version>/ of a module
// (docs/spec/TESTS_FORMAT.md, "Tests of a migration"), around the migrations an install
// executes: Around is an engine.AroundMigrationFunc. A test is a scenario with its
// migration between given/ and expect/; its cases are migration/<version>/<query>.
type MigrationTests struct {
	r     *runner
	tests map[string]map[int64]scenario // by module and version
	// Cases are the cases of the tests that ran, by module.
	Cases map[string][]Case
}

// NewMigrationTests loads the tests of the migrations of the modules of fsys for an
// install into db (a scratch database); nil when there are none. They run over h, which
// is required then (ErrNoHTTP); update and write are those of Suite.
func NewMigrationTests(ctx context.Context, db *sql.DB, fsys fs.FS, opts []engine.Option, h *HTTP, update bool,
	write func(string, []byte) error,
) (*MigrationTests, error) {
	eng, err := engine.New(nil, fsys, opts...)
	if err != nil {
		return nil, err
	}
	inv, err := eng.Inventory()
	if err != nil {
		return nil, err
	}
	tests := map[string]map[int64]scenario{}
	for _, m := range inv.Modules {
		list, err := loadScenarios(fsys, path.Join(m.Dir, project.TestsDir, project.MigrationsDir))
		if err != nil {
			return nil, fmt.Errorf("module %s: %w", m.Name, err)
		}
		for _, s := range list {
			v, err := strconv.ParseInt(s.Name, 10, 64)
			if err != nil {
				continue // not a version: rule test_layout reports it
			}
			s.Case = "migration/" + s.Name
			if tests[m.Name] == nil {
				tests[m.Name] = map[int64]scenario{}
			}
			tests[m.Name][v] = s
		}
	}
	if len(tests) == 0 {
		return nil, nil //nolint:nilnil // no tests
	}
	if h == nil || h.URL == "" {
		return nil, ErrNoHTTP
	}
	database, err := ddl.CurrentDatabase(ctx, db)
	if err != nil {
		return nil, err
	}
	s := &Suite{DB: db, FS: fsys, HTTP: h, Update: update, Write: write}

	return &MigrationTests{
		r: &runner{s: s, inv: inv, database: database}, tests: tests, Cases: map[string][]Case{},
	}, nil
}

// Around runs the test of the migration version of module, if it has one, with apply
// between given/ and expect/; else apply alone.
func (t *MigrationTests) Around(ctx context.Context, module string, version int64,
	apply func(context.Context) error,
) error {
	s, ok := t.tests[module][version]
	if !ok {
		return apply(ctx) // also on the zero MigrationTests: no tests
	}
	cases, err := t.r.scenario(ctx, s, apply)
	t.Cases[module] = append(t.Cases[module], cases...)

	return err
}

// Updated are the .csv files Update wrote.
func (t *MigrationTests) Updated() []string {
	if t.r == nil {
		return nil
	}

	return t.r.updated
}

// errMutation is a mutation of a migration that fails.
var errMutation = errcode.New("sql_failed", "a mutation of the migration fails")

// settleTimeout bounds the wait for the mutations and replicas after a migration.
const settleTimeout = 5 * time.Minute

// between runs f, the migration of a test, then waits until the database has applied
// it: no unfinished mutation (alter_sync = 2 does not wait for the mutations a migration
// starts) and, of a Replicated table, its replication queue fetched (SYSTEM SYNC
// REPLICA), so that expect/ reads the result.
func (r *runner) between(ctx context.Context, f func(context.Context) error) error {
	if f == nil {
		return nil
	}
	if err := f(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	for {
		// A mutation that fails retries forever: its error is the result.
		out, err := r.s.HTTP.post(ctx, r.database, "", "SELECT count(), "+
			"anyIf(table || ': ' || latest_fail_reason, latest_fail_reason != '') FROM system.mutations "+
			"WHERE database = currentDatabase() AND NOT is_done FORMAT TSVRaw")
		if err != nil {
			return err
		}
		n, failure, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
		if failure != "" {
			return fmt.Errorf("%w: %s", errMutation, failure)
		}
		if n == "0" {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the mutations of the migration: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	out, err := r.s.HTTP.post(ctx, r.database, "", "SELECT name FROM system.tables "+
		"WHERE database = currentDatabase() AND engine LIKE 'Replicated%' ORDER BY name FORMAT TSVRaw")
	if err != nil {
		return err
	}
	for name := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if name == "" {
			continue
		}
		if _, err := r.s.HTTP.post(ctx, r.database, "", "SYSTEM SYNC REPLICA "+sqlfile.QuoteName(name)); err != nil {
			return fmt.Errorf("sync replica %s: %w", name, err)
		}
	}

	return nil
}
