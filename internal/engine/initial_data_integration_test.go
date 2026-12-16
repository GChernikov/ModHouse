//go:build integration

package engine_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
)

func TestInitialData(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	src := chtest.Database(t, env)
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	opt := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", InitialData: []string{"journal", "empty"}})
	if env.IsCluster() || env.IsReplicated() {
		// An unsupported topology must refuse even when the source has no data.
		_, err := testEngine(t, env, src, fsys, opt).Dump(t.Context(), "m")
		if err == nil || !strings.Contains(err.Error(), "single-server") {
			t.Fatalf("unsupported topology: %v", err)
		}
		if env.IsReplicated() {
			_, err := testEngine(t, env, src, fsys, opt, engine.WithTopology(engine.Topology{})).Dump(t.Context(), "m")
			if err == nil || !strings.Contains(err.Error(), "Replicated databases") {
				t.Fatalf("misconfigured Replicated source: %v", err)
			}
		}
		return
	}
	ctx := t.Context()
	for _, stmt := range []string{
		"CREATE TABLE journal (id UInt64, value Nullable(String), n Decimal(18, 5), " +
			"at DateTime64(3, 'UTC')) ENGINE = MergeTree ORDER BY id",
		"CREATE TABLE empty (id UInt64) ENGINE = MergeTree ORDER BY id",
		`INSERT INTO journal VALUES
		(2, 'literal ${VALUE}; \'quote\' \\ slash\nnewline', -10.12345, '2026-01-01 00:00:00.123'),
		(1, NULL, 0.00000, '2025-01-01 00:00:00.000'),
		(1, NULL, 0.00000, '2025-01-01 00:00:00.000')`,
	} {
		if _, err := src.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	eng := testEngine(t, env, src, fsys, opt)
	if _, err := eng.Dump(ctx, "m", engine.Objects("journal")); err == nil {
		t.Fatal("partial data dump accepted")
	}
	d, err := eng.Dump(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	fsys = withDump(fsys, d)
	for _, f := range d.InitialData {
		fsys["m/initial_data/"+f.Path] = file(string(f.Content))
	}
	if len(d.InitialData) != 2 || !strings.Contains(string(fsys["m/initial_data/journal.sql"].Data), "${VALUE}") {
		t.Fatalf("data dump metadata: %v", d.InitialData)
	}
	for _, method := range []string{"install", "render"} {
		t.Run(method, func(t *testing.T) {
			dst := chtest.Database(t, env)
			target := testEngine(t, env, dst, fsys, opt)
			if method == "install" {
				installInitialData(t, target)
			} else {
				res, err := target.Render(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := runRendered(t, env, res.SQL); err != nil {
					t.Fatal(err)
				}
			}
			want(t, "rows (including duplicates)", dataRows(t, dst), dataRows(t, src))
			want(t, "empty", chtest.Scalar[uint64](t, dst, "SELECT count() FROM empty"), uint64(0))
			diffOK(t, src, dst)
		})
	}
	// The data operation can fail after DDL. It must never report installed.
	bad := fsys["m/initial_data/journal.sql"]
	fsys["m/initial_data/journal.sql"] = file(strings.Replace(string(bad.Data), "(1,", "('bad',", 1))
	dst := chtest.Database(t, env)
	failed, err := testEngine(t, env, dst, fsys, opt).InstallSchema(ctx)
	if err == nil || failed == nil || failed.Outcome != engine.SchemaIncomplete {
		t.Fatalf("failed insert: %+v %v", failed, err)
	}
	fsys["m/initial_data/journal.sql"] = bad

	// Broken snapshot must refuse before changing the empty target.
	delete(fsys, "m/initial_data/journal.sql")
	dst = chtest.Database(t, env)
	if _, err := testEngine(t, env, dst, fsys, opt).InstallSchema(ctx); err == nil {
		t.Fatal("install accepted missing artifact")
	}
	want(t, "empty target after refusal", len(objectsOf(t, dst)), 0)
}

func dataRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return chtest.Strings(t, db, "SELECT formatRow('Values', id, value, n, at) AS row FROM journal ORDER BY row")
}

func installInitialData(t *testing.T, target *engine.Engine) {
	t.Helper()
	res, err := target.InstallSchema(t.Context())
	if err != nil || res.Outcome != engine.SchemaInstalled {
		t.Fatalf("install: %+v %v", res, err)
	}
	var notEmpty *engine.TargetNotEmptyError
	if _, err := target.InstallSchema(t.Context()); !errors.As(err, &notEmpty) {
		t.Fatalf("second install: %v", err)
	}
}

// The allowlist must never silently omit or truncate a selected table.
func TestInitialDataRefusals(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("single-server initial data")
	}
	src := chtest.Database(t, env)
	for _, q := range []string{
		"CREATE TABLE big (id UInt64) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO big SELECT number FROM numbers(10001)",
		"CREATE TABLE dependent (id UInt64) ENGINE = MergeTree ORDER BY id",
		"CREATE VIEW reader AS SELECT * FROM dependent",
	} {
		if _, err := src.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	fsys := fstest.MapFS{"m/module.yaml": file("")}
	for _, tc := range []struct{ name, reason string }{
		{"missing", "missing"}, {"big", "exceeds"}, {"dependent", "referenced"},
	} {
		opt := engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB", InitialData: []string{tc.name}})
		d, err := testEngine(t, env, src, fsys, opt).Dump(t.Context(), "m")
		if d != nil || err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("%s: dump %+v, error %v", tc.name, d, err)
		}
	}
}
