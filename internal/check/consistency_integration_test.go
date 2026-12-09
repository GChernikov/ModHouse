//go:build integration

package check_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/server"
)

type consistencyEnv struct {
	env   chtest.Env
	on    string
	opts  []engine.Option
	newDB check.NewDatabase
}

func newConsistencyEnv(t *testing.T) *consistencyEnv {
	t.Helper()
	env := chtest.LoadEnv(t)
	c := &consistencyEnv{env: env, opts: []engine.Option{
		engine.WithVars(engine.Vars{"CH_DB": "unused", "CH_PASSWORD": "modhouse"}),
		engine.WithDump(engine.DumpConfig{DatabaseVar: "CH_DB"}),
	}}
	if env.IsCluster() {
		c.on = " ON CLUSTER '{cluster}'"
		c.opts = append(c.opts, engine.WithTopology(engine.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	}
	c.newDB = chtest.Scratch(t, env)
	c.opts = append(c.opts, engine.WithScratch(c.newDB))

	return c
}

// write creates the files (path → SQL with @on) under dir.
func (c *consistencyEnv) write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.ReplaceAll(content, "@on", c.on)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// refresh regenerates schema/ and schema.lock of core in dir from base (empty: none), as
// `schema refresh`.
func (c *consistencyEnv) refresh(t *testing.T, dir, base string) {
	t.Helper()
	if err := c.tryRefresh(t, dir, base); err != nil {
		t.Fatal(err)
	}
}

// one returns the dump of the one module of a schema refresh.
func one(ds []*engine.Dump, err error) (*engine.Dump, error) {
	if err != nil {
		return nil, err
	}

	return ds[0], nil
}

// tryRefresh is refresh returning the error of schema refresh.
func (c *consistencyEnv) tryRefresh(t *testing.T, dir, base string) error {
	t.Helper()
	db, drop, err := c.newDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drop() }()
	eng, err := engine.New(db, os.DirFS(dir), c.opts...)
	if err != nil {
		t.Fatal(err)
	}
	var baseFS fs.FS
	if base != "" {
		baseFS = os.DirFS(base)
	}
	d, err := one(eng.RefreshSchemas(t.Context(), engine.BaseFS(baseFS), engine.Modules("core")))
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(filepath.Join(dir, "core"))
	if err != nil {
		return err
	}
	defer root.Close()

	return d.Write(root, "schema")
}

func (c *consistencyEnv) check(t *testing.T, base, head string) *check.ConsistencyReport {
	t.Helper()
	rep, err := (&check.Consistency{
		Base: os.DirFS(base), Head: os.DirFS(head), Options: c.opts, NewDatabase: c.newDB,
	}).Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return rep
}

func problems(rep *check.ConsistencyReport) map[string]string {
	out := make(map[string]string)
	for _, m := range rep.Modules {
		out[m.Name] = strings.Join(m.Problems(), "\n")
	}

	return out
}

func TestConsistency(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	baseFiles := map[string]string{
		"core/schema/01_table/users.sql": "CREATE TABLE IF NOT EXISTS users@on (id UInt64, name String) " +
			"ENGINE = MergeTree ORDER BY id",
		"core/schema/02_dict/users_dict.sql": "CREATE DICTIONARY IF NOT EXISTS users_dict@on (id UInt64, name String) " +
			"PRIMARY KEY id SOURCE(CLICKHOUSE(QUERY 'SELECT id, name FROM `${CH_DB}`.users' USER 'default' " +
			"PASSWORD '${CH_PASSWORD}')) LIFETIME(0) LAYOUT(HASHED())",
		"core/migrations/20260101000000_users.sql": "CREATE TABLE IF NOT EXISTS users@on (id UInt64, name String) " +
			"ENGINE = MergeTree ORDER BY id",
		"reports/module.yaml": "depends_on: [core]\n",
		"reports/migrations/20260102000000_daily.sql": "CREATE TABLE IF NOT EXISTS daily@on (d Date) " +
			"ENGINE = MergeTree ORDER BY d",
	}
	migration := map[string]string{
		"core/migrations/20260103000000_score.sql": "ALTER TABLE users@on ADD COLUMN IF NOT EXISTS score UInt32",
	}
	newSchema := map[string]string{
		"core/schema/01_table/users.sql": "CREATE TABLE IF NOT EXISTS users@on (id UInt64, name String, " +
			"score UInt32) ENGINE = MergeTree ORDER BY id",
	}
	base := t.TempDir()
	c.write(t, base, baseFiles)
	c.refresh(t, base, "")

	// head builds a variant of base with extra files.
	head := func(t *testing.T, extra ...map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(base)); err != nil {
			t.Fatal(err)
		}
		for _, files := range extra {
			c.write(t, dir, files)
		}

		return dir
	}

	// The cases are independent: each builds its own head and scratch databases.
	t.Run("unchanged", func(t *testing.T) {
		t.Parallel()
		if rep := c.check(t, base, head(t)); !rep.Unchanged || !rep.OK() {
			t.Fatalf("unchanged: %+v", rep)
		}
	})

	t.Run("migration and schema refresh", func(t *testing.T) {
		t.Parallel()
		good := head(t, migration)
		c.refresh(t, good, base)
		if rep := c.check(t, base, good); !rep.OK() || len(rep.Modules) != 2 {
			t.Fatalf("migration + schema refresh: %v", problems(rep))
		}
	})

	// A stale lock is a finding even when both databases agree. Check core alone:
	// a fresh install including the migration-only dependent would execute its
	// migrations before core's deferred ones and is refused.
	t.Run("forgotten refresh", func(t *testing.T) {
		t.Parallel()
		h := head(t, migration, map[string]string{
			"core/migrations/20260104000000_scores.sql": "CREATE TABLE IF NOT EXISTS scores@on (id UInt64) " +
				"ENGINE = MergeTree ORDER BY id",
		})
		for _, isolated := range []bool{false, true} {
			rep, err := (&check.Consistency{
				Base: os.DirFS(base), Head: os.DirFS(h), Options: c.opts, NewDatabase: c.newDB,
				Modules: []string{"core"}, Isolated: isolated,
			}).Check(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			got := problems(rep)
			if !strings.Contains(got["core"], "20260104000000_scores.sql: not included by schema.lock") ||
				!strings.Contains(got["core"], "core/users: differs from a fresh install") ||
				strings.Contains(got["core"], engine.EditHint) {
				t.Fatalf("forgotten refresh, isolated %v: %v", isolated, got)
			}
		}
		_, err := (&check.Consistency{
			Base: os.DirFS(base), Head: os.DirFS(h), Options: c.opts, NewDatabase: c.newDB,
		}).Check(t.Context())
		var lockErr *engine.SchemaLockError
		if !errors.As(err, &lockErr) || !strings.Contains(err.Error(), "before dependency core") {
			t.Fatalf("unsafe dependency order: %v", err)
		}
	})

	// schema/ edited by hand without a migration, schema.lock stale: the problem names
	// the edited file.
	t.Run("forgotten migration", func(t *testing.T) {
		t.Parallel()
		got := problems(c.check(t, base, head(t, newSchema)))
		if !strings.Contains(got["core"], "object users: DDL mismatch") ||
			!strings.Contains(got["core"], "object users: core/schema/01_table/users.sql changed since the base and "+
				"does not create what the migrations give: "+engine.EditHint) ||
			!strings.Contains(got["core"], "schema.lock: core/users: differs from a fresh install") {
			t.Fatalf("forgotten migration: %v", got)
		}
	})

	// Rule down_roundtrip (warning by default): the new migrations that all have Down
	// return the schema to the base and to HEAD again. A Down that leaves the column, or
	// that fails, is a warning; a new migration without Down is not checked.
	t.Run("down roundtrip", func(t *testing.T) {
		t.Parallel()
		up := "ALTER TABLE users@on ADD COLUMN IF NOT EXISTS score UInt32\n-- +modhouse down\n"
		for name, tc := range map[string]struct{ down, want string }{
			"reverts":  {"ALTER TABLE users@on DROP COLUMN IF EXISTS score", ""},
			"leaves":   {"SELECT 1", "after Down, object users differs from the schema of the base"},
			"fails":    {"ALTER TABLE nope@on DROP COLUMN x", "Down of module core:"},
			"optional": {"", ""},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				mig := up + tc.down
				if tc.down == "" {
					mig = "ALTER TABLE users@on ADD COLUMN IF NOT EXISTS score UInt32"
				}
				h := head(t, map[string]string{"core/migrations/20260103000000_score.sql": mig})
				c.refresh(t, h, base)
				rep := c.check(t, base, h)
				var warnings []string
				for _, m := range rep.Modules {
					warnings = append(warnings, m.Warnings()...)
				}
				got := strings.Join(warnings, "\n")
				if !rep.OK() || tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
					t.Fatalf("ok %v, problems %v, warnings %q, want %q", rep.OK(), problems(rep), got, tc.want)
				}
			})
		}
	})

	// schema/ and the migration agree, but schema.lock is the old one.
	// Select core alone to test the lock, independently of the dependency-order
	// refusal covered by "forgotten refresh".
	t.Run("stale schema.lock", func(t *testing.T) {
		t.Parallel()
		rep, err := (&check.Consistency{
			Base: os.DirFS(base), Head: os.DirFS(head(t, migration, newSchema)), Options: c.opts,
			NewDatabase: c.newDB, Modules: []string{"core"},
		}).Check(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := problems(rep)
		if rep.OK() || len(rep.Modules) != 1 || !rep.Modules[0].Diff.OK() ||
			!strings.Contains(got["core"], "schema.lock: core/users") ||
			!strings.Contains(got["core"], "20260103000000_score.sql: not included by schema.lock") {
			t.Fatalf("stale schema.lock: %v", got)
		}
	})
}

// TestRefreshSeveralModules: one scratch install refreshes several modules; an object a
// migration created but no schema/ declares yet goes to the module of the migration,
// also when another module has no prefix.
func TestRefreshSeveralModules(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	base := t.TempDir()
	files := map[string]string{
		"core/schema/01_table/users.sql":           "CREATE TABLE IF NOT EXISTS users@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"core/migrations/20260101000000_users.sql": "CREATE TABLE IF NOT EXISTS users@on (id UInt64) ENGINE = MergeTree ORDER BY id",
		"reports/module.yaml":                      "depends_on: [core]\n",
		"reports/schema/01_table/daily.sql":        "CREATE TABLE IF NOT EXISTS daily@on (d Date) ENGINE = MergeTree ORDER BY d",
		"reports/migrations/20260102000000_daily.sql": "CREATE TABLE IF NOT EXISTS daily@on (d Date) " +
			"ENGINE = MergeTree ORDER BY d",
	}
	c.write(t, base, files)
	head := t.TempDir()
	c.write(t, head, files)
	c.write(t, head, map[string]string{
		"reports/migrations/20260103000000_weekly.sql": "CREATE TABLE IF NOT EXISTS weekly@on (w Date) " +
			"ENGINE = MergeTree ORDER BY w",
		"core/migrations/20260104000000_scores.sql": "CREATE TABLE IF NOT EXISTS scores@on (id UInt64) " +
			"ENGINE = MergeTree ORDER BY id",
	})
	db, drop, err := c.newDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drop() }()
	eng, err := engine.New(db, os.DirFS(head), c.opts...)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := eng.RefreshSchemas(t.Context(), engine.BaseFS(os.DirFS(base)))
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string][]string)
	for _, d := range ds {
		for _, f := range d.Files {
			got[d.Module] = append(got[d.Module], f.Object)
		}
	}
	for _, objs := range got {
		slices.Sort(objs) // files by path: a new object goes to the root of schema/
	}
	if strings.Join(got["core"], ",") != "scores,users" || strings.Join(got["reports"], ",") != "daily,weekly" {
		t.Fatalf("dumped objects: %v", got)
	}
}

// With data_type_default_nullable in the profile, CREATE makes a column without NULL /
// NOT NULL Nullable and ALTER ADD COLUMN does not before 26.10: the upgrade path and a
// fresh install differ, the proof of schema refresh and the report of check consistency
// name it a fact of the server (docs/research/SERVER_FACTS.md, A5).
func TestConsistencyNullableProfile(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	sep := "?"
	if strings.Contains(c.env.DSN, "?") {
		sep = "&"
	}
	env := c.env
	env.DSN += sep + "data_type_default_nullable=1"
	c.newDB = chtest.Scratch(t, env)
	c.opts = append(c.opts, engine.WithScratch(c.newDB))
	files := map[string]string{
		"core/schema/01_table/t.sql":           "CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY tuple()",
		"core/migrations/20260101000000_t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64) ENGINE = MergeTree ORDER BY tuple()",
	}
	base := t.TempDir()
	c.write(t, base, files)
	c.refresh(t, base, "")
	head := t.TempDir()
	if err := os.CopyFS(head, os.DirFS(base)); err != nil {
		t.Fatal(err)
	}
	c.write(t, head, map[string]string{
		"core/migrations/20260102000000_v.sql": "ALTER TABLE t@on ADD COLUMN IF NOT EXISTS v UInt8",
		"core/schema/01_table/t.sql":           "CREATE TABLE IF NOT EXISTS t@on (id UInt64, v UInt8) ENGINE = MergeTree ORDER BY tuple()",
	})
	var version string
	if err := chtest.Open(t, env).QueryRowContext(t.Context(), "SELECT version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	err := c.tryRefresh(t, head, base)
	var pe *engine.ProofError
	switch {
	case !server.Older(version, "26.10") && err != nil:
		t.Fatal(err)
	case server.Older(version, "26.10") && (!errors.As(err, &pe) || !strings.Contains(err.Error(), "differ in Nullable only")):
		t.Fatalf("ClickHouse %s: want the proof of refresh to name the Nullable difference, got %v", version, err)
	}
	got := problems(c.check(t, base, head))["core"]
	if server.Older(version, "26.10") {
		if !strings.Contains(got, "object t: DDL mismatch") || !strings.Contains(got, "differ in Nullable only") {
			t.Fatalf("ClickHouse %s: want the Nullable difference named, got %s", version, got)
		}
	} else if got != "" {
		t.Fatalf("ClickHouse %s: %s", version, got)
	}
}

// A table with add_minmax_index_for_numeric_columns: after an ALTER, 25.5–25.8 print its
// implicit auto_minmax_index_* indexes, which a CREATE refuses. Refresh writes a file
// without them, and the upgrade path equals a fresh install (GUESSES #56).
func TestImplicitMinmaxIndexes(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	const settings = " ENGINE = MergeTree ORDER BY id SETTINGS add_minmax_index_for_numeric_columns = 1"
	files := map[string]string{
		"core/schema/01_table/t.sql":           "CREATE TABLE IF NOT EXISTS t@on (id UInt64, f Float64)" + settings,
		"core/migrations/20260101000000_t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64, f Float64)" + settings,
	}
	base := t.TempDir()
	c.write(t, base, files)
	c.refresh(t, base, "")
	head := t.TempDir()
	if err := os.CopyFS(head, os.DirFS(base)); err != nil {
		t.Fatal(err)
	}
	c.write(t, head, map[string]string{
		"core/migrations/20260102000000_n.sql": "ALTER TABLE t@on ADD COLUMN IF NOT EXISTS n UInt32",
	})
	c.refresh(t, head, base)
	written, err := os.ReadFile(filepath.Join(head, "core", "schema", "01_table", "t.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(written), "auto_minmax_index") || !strings.Contains(string(written), "`n` UInt32") {
		t.Fatalf("refreshed t.sql:\n%s", written)
	}
	if got := problems(c.check(t, base, head))["core"]; got != "" {
		t.Fatalf("consistency: %s", got)
	}
}
