//go:build e2e

package examples_test

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestGooseBaseline proves that the moving journal travels with each snapshot,
// without teaching ModHouse anything about goose's internal table layout.
func TestGooseBaseline(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("initial_data supports one server")
	}
	g := newGooseProject(t, env)
	ref := g.database(t)
	want(t, "goose up to X", g.up(t, ref, 2), []int64{1, 2})
	g.modhouse(t, ref, 0, "schema", "dump", "--module", "shop")
	base := g.snapshot(t)

	// Three consecutive merge requests, including the last, which changes only data.
	for version := 3; version <= 5; version++ {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			g.restore(t, base)
			a := g.database(t)
			g.modhouse(t, a, 0, "schema", "install")
			want(t, "pending at BASE", g.pending(t, a, version), []int64{int64(version)})
			want(t, "new migration", g.up(t, a, version), []int64{int64(version)})
			want(t, "not applied again", g.up(t, a, version), []int64(nil))
			g.modhouse(t, a, 0, "schema", "dump", "--module", "shop")
			head := g.snapshot(t)
			g.modhouse(t, a, 0, "schema", "dump", "--module", "shop")
			want(t, "stable full dump", g.snapshot(t), head)

			// B uses HEAD as committed, not A's migration history.
			b := g.database(t)
			g.modhouse(t, b, 0, "schema", "install")
			want(t, "pending at HEAD", g.pending(t, b, version), []int64(nil))
			want(t, "journal rows", journalRows(t, b), journalRows(t, a))
			g.modhouse(t, nil, 0, "lint")
			g.modhouse(t, nil, 0, "diff", "--source", a.dsn, "--target", b.dsn)

			// A stale baseline is detected by goose even if the DDL did not change.
			g.restore(t, base)
			stale := g.database(t)
			g.modhouse(t, stale, 0, "schema", "install")
			want(t, "stale journal", g.pending(t, stale, version), []int64{int64(version)})
			diffCode := 2
			if version == 5 {
				diffCode = 0
			}
			g.modhouse(t, nil, diffCode, "diff", "--source", a.dsn, "--target", stale.dsn)
			base = head
		})
	}
}

func journalRows(t *testing.T, db *gooseDB) []string {
	t.Helper()
	return chtest.Strings(t, db.db, "SELECT formatRow('Values', version_id, is_applied, date, tstamp) "+
		"FROM goose_db_version ORDER BY version_id, tstamp")
}

// gooseProject is a copy of examples/goose: the files of ModHouse and the migrations of
// goose, of which a merge request takes the first ones.
type gooseProject struct {
	env chtest.Env
	dir string
	bin string
}

type gooseDB struct {
	dsn, name string
	db        *sql.DB
}

func newGooseProject(t *testing.T, env chtest.Env) *gooseProject {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("goose")); err != nil {
		t.Fatal(err)
	}

	return &gooseProject{env: env, dir: dir, bin: binary(t)}
}

func (g *gooseProject) database(t *testing.T) *gooseDB {
	t.Helper()
	e, db := chtest.NewDatabase(t, g.env)

	return &gooseDB{dsn: e.DSN, name: e.Database(), db: db}
}

// provider is goose with the first n migrations of the example.
func (g *gooseProject) provider(t *testing.T, db *gooseDB, n int) *goose.Provider {
	t.Helper()
	dir := t.TempDir()
	files, err := filepath.Glob(filepath.Join(g.dir, "migrations", "*.sql"))
	if err != nil || len(files) < n {
		t.Fatalf("migrations %v: %v", files, err)
	}
	slices.Sort(files)
	for _, f := range files[:n] {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := goose.NewProvider(goose.DialectClickHouse, db.db, os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}

	return p
}

// up runs goose up with the first n migrations and returns the versions it applied.
func (g *gooseProject) up(t *testing.T, db *gooseDB, n int) []int64 {
	t.Helper()
	res, err := g.provider(t, db, n).Up(t.Context())
	if err != nil {
		t.Fatalf("goose up: %v", err)
	}
	out := make([]int64, 0, len(res))
	for _, r := range res {
		out = append(out, r.Source.Version)
	}

	return out
}

// pending returns the versions of the first n migrations goose would apply.
func (g *gooseProject) pending(t *testing.T, db *gooseDB, n int) []int64 {
	t.Helper()
	st, err := g.provider(t, db, n).Status(t.Context())
	if err != nil {
		t.Fatalf("goose status: %v", err)
	}
	out := make([]int64, 0, len(st))
	for _, s := range st {
		if s.State == goose.StatePending {
			out = append(out, s.Source.Version)
		}
	}

	return out
}

// snapshot returns the files of the snapshot of shop, by path.
func (g *gooseProject) snapshot(t *testing.T) map[string]string {
	t.Helper()
	out := make(map[string]string)
	root := filepath.Join(g.dir, "modules", "shop")
	for _, p := range []string{"schema/*.sql", "initial_data/*.sql", "schema.lock"} {
		files, _ := filepath.Glob(filepath.Join(root, p))
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			out[f] = string(data)
		}
	}

	return out
}

// restore puts back the files of a snapshot (a checkout of its commit).
func (g *gooseProject) restore(t *testing.T, files map[string]string) {
	t.Helper()
	for _, sub := range []string{"schema", "initial_data"} {
		files, _ := filepath.Glob(filepath.Join(g.dir, "modules", "shop", sub, "*.sql"))
		for _, f := range files {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, f := range slices.Sorted(maps.Keys(files)) {
		if err := os.WriteFile(f, []byte(files[f]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// modhouse runs the binary in the project on db (nil: no database) and checks its exit
// code.
func (g *gooseProject) modhouse(t *testing.T, db *gooseDB, exit int, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), g.bin, args...)
	cmd.Dir = g.dir
	cmd.Env = append(os.Environ(), "MODHOUSE_DSN=", "CLICKHOUSE_DB=")
	if db != nil {
		cmd.Env = append(cmd.Env, "MODHOUSE_DSN="+db.dsn, "CLICKHOUSE_DB="+db.name)
	}
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	if code != exit {
		t.Fatalf("modhouse %s: exit %d, want %d\n%s", strings.Join(args, " "), code, exit, out)
	}
}

func want[T any](t *testing.T, what string, got, want T) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) { // an empty list is nil or not
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}
