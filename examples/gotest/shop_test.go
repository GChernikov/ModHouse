// Package gotest shows a Go test suite for a modhouse project: it installs the modules
// of examples/shop into a scratch database, checks schema.lock, runs the tests of the
// modules (modhousetest) and adds an assertion written in Go; TestShopCheck runs the
// steps of `modhouse check` (modhousetest.RunProject).
//
// Start the ClickHouse of examples/shop (`docker compose up -d --wait` there) and run
//
//	SHOP_TEST_DSN=clickhouse://default:shop@localhost:19000/shop go test ./examples/gotest
//
// Without SHOP_TEST_DSN the test is skipped.
package gotest_test

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/config"
	"github.com/gchernikov/modhouse/modhousetest"
)

func TestShop(t *testing.T) {
	dsn := os.Getenv("SHOP_TEST_DSN")
	if dsn == "" {
		t.Skip("SHOP_TEST_DSN is not set")
	}
	ctx := t.Context()

	// The project's own configuration: topology, vars, dump rules.
	cfg, err := config.Load("../shop/modhouse.yaml", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetDSN(dsn)
	if u := os.Getenv("SHOP_TEST_HTTP_URL"); u != "" {
		cfg.Connection.HTTPURL = u
	}

	// A scratch database per run (ON CLUSTER), dropped at the end.
	db := scratch(t, cfg)
	fsys := os.DirFS(cfg.ModulesPath())
	eng, err := modhouse.New(db, fsys, cfg.Options()...)
	if err != nil {
		t.Fatal(err)
	}
	// InstallScratch points ${CH_DB} at the scratch database.
	if err := eng.InstallScratch(ctx); err != nil {
		t.Fatal(err)
	}

	t.Run("schema.lock", func(t *testing.T) {
		if err := eng.CheckSchemaLock(ctx); err != nil {
			t.Fatal(err)
		}
	})

	// Smoke, contracts, scenarios and layer dependencies of every module, one subtest
	// per case.
	t.Run("modules", func(t *testing.T) {
		auth, err := cfg.Connection.Auth()
		if err != nil {
			t.Fatal(err)
		}
		modhousetest.Run(t, &modhousetest.Suite{
			DB: db, FS: fsys, Options: cfg.Options(), TestEnvironment: true,
			// JSON checks go to the same (scratch) database over the HTTP interface.
			HTTP: &modhousetest.HTTP{URL: cfg.Connection.HTTPURL, User: auth.Username, Password: auth.Password},
		})
	})

	// An assertion that is easier in Go than in a scenario file: random orders end up in
	// the daily revenue with the same totals per day.
	t.Run("daily revenue totals", func(t *testing.T) {
		dailyRevenueTotals(ctx, t, db)
	})
}

// TestShopCheck runs what `modhouse check` runs, from go test: validate, a fresh install
// into a scratch database, the tests of the modules, check consistency — each step a
// subtest. The base revision here is the working tree itself (no new migrations); a
// pipeline gives the modules at the base ref of the change.
func TestShopCheck(t *testing.T) {
	dsn := os.Getenv("SHOP_TEST_DSN")
	if dsn == "" {
		t.Skip("SHOP_TEST_DSN is not set")
	}
	cfg, err := config.Load("../shop/modhouse.yaml", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.SetDSN(dsn)
	newDB, closeAdmin, err := cfg.ScratchDatabases(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeAdmin() })
	auth, err := cfg.Connection.Auth()
	if err != nil {
		t.Fatal(err)
	}
	fsys := os.DirFS(cfg.ModulesPath())
	http := &modhousetest.HTTP{URL: cfg.Connection.HTTPURL, User: auth.Username, Password: auth.Password}
	if u := os.Getenv("SHOP_TEST_HTTP_URL"); u != "" {
		http.URL = u
	}
	modhousetest.RunProject(t, &modhousetest.Project{
		Base: fsys, Head: fsys, Options: cfg.Options(), NewDatabase: newDB, HTTP: http,
	})
}

func scratch(t *testing.T, cfg *config.Config) *sql.DB {
	t.Helper()
	ctx := t.Context()
	newDB, closeAdmin, err := cfg.ScratchDatabases(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeAdmin() })
	db, drop, err := newDB(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := drop(); err != nil {
			t.Error(err)
		}
	})

	return db
}

func dailyRevenueTotals(ctx context.Context, t *testing.T, db *sql.DB) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec("TRUNCATE TABLE orders")
	exec("TRUNCATE TABLE reports__daily_revenue")

	want := make(map[string]decimal.Decimal)
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO orders (id, customer_id, amount, created_at)")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	for id := range 500 {
		at := start.Add(time.Duration(rand.IntN(7*24)) * time.Hour)
		amount := decimal.New(int64(rand.IntN(100_000)), -2)
		if _, err := stmt.ExecContext(ctx, uint64(id), uint64(rand.IntN(50)), amount, at); err != nil {
			t.Fatal(err)
		}
		day := at.Format(time.DateOnly)
		want[day] = want[day].Add(amount)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rows, err := db.QueryContext(ctx, "SELECT toString(day), sum(revenue) FROM reports__daily_revenue GROUP BY day")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := 0
	for rows.Next() {
		var day string
		var revenue decimal.Decimal
		if err := rows.Scan(&day, &revenue); err != nil {
			t.Fatal(err)
		}
		if !revenue.Equal(want[day]) {
			t.Errorf("%s: revenue %s, want %s", day, revenue, want[day])
		}
		got++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got != len(want) {
		t.Errorf("%d days, want %d", got, len(want))
	}
}
