//go:build integration

package modhousetest_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/modhousetest"
)

type consistencyEnv struct {
	env   chtest.Env
	on    string
	opts  []modhouse.Option
	newDB modhousetest.NewDatabase
}

func newConsistencyEnv(t *testing.T) *consistencyEnv {
	t.Helper()
	env := chtest.LoadEnv(t)
	c := &consistencyEnv{env: env, opts: []modhouse.Option{
		modhouse.WithVars(modhouse.Vars{"CH_DB": "unused", "CH_PASSWORD": "modhouse"}),
		modhouse.WithDump(modhouse.DumpConfig{DatabaseVar: "CH_DB", Replace: []modhouse.ReplaceRule{
			{Pattern: `PASSWORD '\[HIDDEN\]'`, Replacement: "PASSWORD '${CH_PASSWORD}'"},
		}}),
	}}
	cluster := ""
	if env.IsCluster() {
		cluster = env.Cluster
		c.on = " ON CLUSTER '{cluster}'"
		c.opts = append(c.opts, modhouse.WithTopology(modhouse.Topology{Cluster: "{cluster}", InsertQuorum: 2}))
	}
	c.newDB = modhousetest.ScratchDatabases(chtest.Open(t, env), cluster, chtest.Opener(env))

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
	db, drop, err := c.newDB(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = drop() }()
	eng, err := modhouse.New(db, os.DirFS(dir), c.opts...)
	if err != nil {
		t.Fatal(err)
	}
	var baseFS fs.FS
	if base != "" {
		baseFS = os.DirFS(base)
	}
	d, err := eng.RefreshSchema(t.Context(), baseFS, "core")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Write(filepath.Join(dir, "core", "schema"), filepath.Join(dir, "core", "schema.lock")); err != nil {
		t.Fatal(err)
	}
}

func (c *consistencyEnv) check(t *testing.T, base, head string) *modhousetest.ConsistencyReport {
	t.Helper()
	rep, err := (&modhousetest.Consistency{
		Base: os.DirFS(base), Head: os.DirFS(head), Options: c.opts, NewDatabase: c.newDB,
	}).Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return rep
}

func problems(rep *modhousetest.ConsistencyReport) map[string]string {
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

	// The migration without a schema refresh: the upgraded database has the column.
	// reports installs core as its dependency and sees the same difference.
	t.Run("forgotten refresh", func(t *testing.T) {
		t.Parallel()
		got := problems(c.check(t, base, head(t, migration)))
		if !strings.Contains(got["core"], "object users: DDL mismatch") ||
			!strings.Contains(got["reports"], "object users: DDL mismatch") {
			t.Fatalf("forgotten refresh: %v", got)
		}
	})

	// schema/ edited by hand without a migration, schema.lock stale.
	t.Run("forgotten migration", func(t *testing.T) {
		t.Parallel()
		got := problems(c.check(t, base, head(t, newSchema)))
		if !strings.Contains(got["core"], "object users: DDL mismatch") ||
			!strings.Contains(got["core"], "schema.lock: core/users: differs from a fresh install") {
			t.Fatalf("forgotten migration: %v", got)
		}
	})

	// schema/ and the migration agree, but schema.lock is the old one.
	t.Run("stale schema.lock", func(t *testing.T) {
		t.Parallel()
		got := problems(c.check(t, base, head(t, migration, newSchema)))
		if strings.Contains(got["core"], "DDL mismatch") || !strings.Contains(got["core"], "schema.lock: core/users") {
			t.Fatalf("stale schema.lock: %v", got)
		}
	})
}
