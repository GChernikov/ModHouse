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

// TestGooseBaseline (docs/guides/EXTERNAL_MIGRATOR.md): goose keeps the history, ModHouse
// the snapshot of the schema at a version X of goose. A database installed from the
// snapshot, with the journal of goose restored for X, gets from goose only the
// migrations after X; the snapshot of the next merge request is dumped from such a
// database and its install equals the upgraded one, a stale one does not.
func TestGooseBaseline(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.IsCluster() || env.IsReplicated() {
		t.Skip("the example is written for one server")
	}
	g := newGooseProject(t, env)

	// Once: a reference database brought to X by goose, its snapshot and baseline.
	ref := g.database(t)
	want(t, "goose up to X", g.up(t, ref, 2), []int64{1, 2})
	g.modhouse(t, ref, 0, "schema", "dump", "--module", "shop")
	g.writeBaseline(t, g.applied(t, ref))
	base := g.snapshot(t)

	// A new database from the snapshot: nothing is left for goose.
	fresh := g.database(t)
	g.modhouse(t, fresh, 0, "schema", "install")
	g.restoreBaseline(t, fresh)
	want(t, "pending after the baseline", g.pending(t, fresh, 2), []int64(nil))

	// A merge request adds migration 3. A: BASE snapshot + baseline X, then goose runs
	// only 3; the dump of A over the files of HEAD is the snapshot of HEAD, baseline Y.
	a := g.database(t)
	g.modhouse(t, a, 0, "schema", "install")
	g.restoreBaseline(t, a)
	want(t, "pending of the merge request", g.pending(t, a, 3), []int64{3})
	want(t, "applied by goose", g.up(t, a, 3), []int64{3})
	g.modhouse(t, a, 0, "schema", "dump", "--module", "shop")
	g.writeBaseline(t, g.applied(t, a))
	want(t, "baseline Y", g.readBaseline(t), []int64{1, 2, 3})
	// Dumped again from A, the snapshot does not change.
	head := g.snapshot(t)
	g.modhouse(t, a, 0, "schema", "dump", "--module", "shop")
	want(t, "the snapshot dumped again", g.snapshot(t), head)

	// B: the snapshot of HEAD installed and its baseline restored is A, but for the journal
	// of goose (dump.exclude); a snapshot left at BASE is not.
	b := g.database(t)
	g.modhouse(t, b, 0, "schema", "install")
	g.restoreBaseline(t, b)
	want(t, "pending after baseline Y", g.pending(t, b, 3), []int64(nil))
	g.modhouse(t, nil, 0, "lint")
	g.modhouse(t, nil, 0, "diff", "--source", a.dsn, "--target", b.dsn)
	stale := g.database(t)
	g.restore(t, base)
	g.modhouse(t, stale, 0, "schema", "install")
	g.modhouse(t, nil, 2, "diff", "--source", a.dsn, "--target", stale.dsn)
	g.restore(t, head)

	// The next merge request adds migration 4: on B, which started from the snapshot of
	// HEAD, goose runs 4 only, once; the journal has every version once.
	want(t, "pending of the next merge request", g.pending(t, b, 4), []int64{4})
	want(t, "applied by goose", g.up(t, b, 4), []int64{4})
	want(t, "applied again", g.up(t, b, 4), []int64(nil))
	want(t, "the journal of goose", chtest.Strings(t, b.db,
		"SELECT toString(version_id) FROM goose_db_version ORDER BY version_id"), []string{"0", "1", "2", "3", "4"})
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

// applied returns the versions goose applied to db.
func (g *gooseProject) applied(t *testing.T, db *gooseDB) []int64 {
	t.Helper()
	versions := chtest.Strings(t, db.db, "SELECT toString(version_id) FROM goose_db_version "+
		"WHERE is_applied AND version_id > 0 ORDER BY version_id")
	out := make([]int64, 0, len(versions))
	for _, v := range versions {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}

	return out
}

// restoreBaseline is the script of the project that writes the journal of goose for the
// versions of baseline.txt, after the snapshot is installed: goose creates its table, as
// on its first run, and the rows of the versions are those it writes for an applied
// migration.
func (g *gooseProject) restoreBaseline(t *testing.T, db *gooseDB) {
	t.Helper()
	baseline := g.readBaseline(t)
	if _, err := g.provider(t, db, len(baseline)).Status(t.Context()); err != nil {
		t.Fatalf("create the journal of goose: %v", err)
	}
	for _, v := range baseline {
		if _, err := db.db.ExecContext(t.Context(),
			"INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", v); err != nil {
			t.Fatal(err)
		}
	}
}

func (g *gooseProject) writeBaseline(t *testing.T, versions []int64) {
	t.Helper()
	var b strings.Builder
	for _, v := range versions {
		b.WriteString(strconv.FormatInt(v, 10) + "\n")
	}
	if err := os.WriteFile(filepath.Join(g.dir, "baseline.txt"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (g *gooseProject) readBaseline(t *testing.T) []int64 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(g.dir, "baseline.txt"))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int64, 0, strings.Count(string(data), "\n"))
	for f := range strings.FieldsSeq(string(data)) {
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}

	return out
}

// snapshot returns the files of the snapshot of shop and baseline.txt, by path.
func (g *gooseProject) snapshot(t *testing.T) map[string]string {
	t.Helper()
	out := make(map[string]string)
	root := filepath.Join(g.dir, "modules", "shop")
	for _, p := range []string{"schema/*.sql", "schema.lock"} {
		files, _ := filepath.Glob(filepath.Join(root, p))
		for _, f := range files {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			out[f] = string(data)
		}
	}
	if data, err := os.ReadFile(filepath.Join(g.dir, "baseline.txt")); err == nil {
		out[filepath.Join(g.dir, "baseline.txt")] = string(data)
	}

	return out
}

// restore puts back the files of a snapshot (a checkout of its commit).
func (g *gooseProject) restore(t *testing.T, files map[string]string) {
	t.Helper()
	sql, _ := filepath.Glob(filepath.Join(g.dir, "modules", "shop", "schema", "*.sql"))
	for _, f := range sql {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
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
