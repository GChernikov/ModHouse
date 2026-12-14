package publish

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/project"
)

// tree returns the files under dir by path.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// dumpedModule is a module directory with the files of an earlier dump.
func dumpedModule(t *testing.T) (string, *os.Root) {
	t.Helper()
	dir := t.TempDir()
	lock := &project.Lock{ServerVersion: "1", Objects: map[string]project.LockObject{
		"rows": {Kind: "table", File: "rows.sql", InitialData: &project.InitialData{Rows: 1, SHA256: "x"}},
	}}
	for p, s := range map[string]string{
		"module.yaml": "", "schema/a/old.sql": "old", "schema/gone/gone.sql": "gone", "schema/notes.md": "notes",
		"schema.lock": string(lock.Marshal()), "data/rows.jsonl": "{}\n", "data/mine.jsonl": "{}\n",
	} {
		f := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })

	return dir, root
}

func newFiles() *Files {
	return &Files{
		Schema: map[string][]byte{"a/old.sql": []byte("new")},
		Data:   map[string][]byte{"old.jsonl": []byte("{\"a\":1}\n")},
		Lock: &project.Lock{
			Version: project.LockVersion, ServerVersion: "2",
			Objects: map[string]project.LockObject{"old": {
				Kind: "table", File: "a/old.sql", DDL: "CREATE TABLE old",
				InitialData: &project.InitialData{Rows: 1, SHA256: "y"},
			}},
		},
	}
}

// dumpedTree are the files of dumpedModule after newFiles: without the rows of the old
// lock, with the file next to them that no lock has.
func dumpedTree(f *Files) map[string]string {
	return map[string]string{
		"module.yaml": "", "schema/a/old.sql": "new", "schema/notes.md": "notes", "schema.lock": string(f.Lock.Marshal()),
		"data/old.jsonl": "{\"a\":1}\n", "data/mine.jsonl": "{}\n",
	}
}

// TestWriteReplaces: a full dump replaces the SQL files and the lock and the rows, keeps the
// other files of the directories and leaves nothing behind.
func TestWriteReplaces(t *testing.T) {
	dir, root := dumpedModule(t)
	d := newFiles()
	if err := Write(root, "schema", d); err != nil {
		t.Fatal(err)
	}
	want := dumpedTree(d)
	if got := tree(t, dir); !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, project.DumpDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s stays: %v", project.DumpDir, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "schema", "gone")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an empty folder stays: %v", err)
	}
}

// TestWriteKeeps: what a full dump takes for its own is a .sql in no hidden folder; links,
// modes and other files are kept. A part keeps the other .sql files too.
func TestWriteKeeps(t *testing.T) {
	for name, partial := range map[string]bool{"full": false, "a part": true} {
		dir, root := dumpedModule(t)
		for _, p := range []string{"schema/.local/x.sql", "schema/b/.y/z.sql", "schema/b/run.sh", "schema/b/c/d.sql"} {
			if err := root.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(p, []byte("mine"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := root.Symlink("notes.md", "schema/link.md"); err != nil {
			t.Fatal(err)
		}
		d := newFiles()
		want := []string{
			"schema/.local/x.sql", "schema/a/old.sql", "schema/b/.y/z.sql", "schema/b/run.sh", "schema/link.md",
			"schema/notes.md",
		}
		if partial {
			d.Merge = func(*os.Root) (*project.Lock, error) { return d.Lock, nil }
			want = append(want, "schema/b/c/d.sql", "schema/gone/gone.sql")
		}
		if err := Write(root, "schema", d); err != nil {
			t.Fatal(err)
		}
		got := slices.Collect(maps.Keys(tree(t, dir)))
		got = slices.DeleteFunc(got, func(p string) bool { return !strings.HasPrefix(p, "schema/") })
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
		if i, err := root.Stat("schema/b/run.sh"); err != nil || i.Mode().Perm() != 0o700 {
			t.Errorf("%s: the mode of a file: %v %v", name, i, err)
		}
		if to, err := root.Readlink("schema/link.md"); err != nil || to != "notes.md" {
			t.Errorf("%s: a link: %q %v", name, to, err)
		}
	}
}

// TestWriteFailure: an error at any step leaves the module as it was.
func TestWriteFailure(t *testing.T) {
	boom := errors.New("disk full")
	for step := 1; step <= 6; step++ {
		dir, root := dumpedModule(t)
		before := tree(t, dir)
		dirs, err := newFiles().stage(root, "schema")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		err = swap(root, dirs, func(from, to string) error {
			if n++; n == step {
				return boom
			}

			return root.Rename(from, to)
		})
		if !errors.Is(err, boom) {
			t.Fatalf("rename %d: %v", step, err)
		}
		if got := tree(t, dir); !maps.Equal(got, before) {
			t.Errorf("rename %d: the module became %v, was %v", step, got, before)
		}
	}

	// The staging fails: a file where the dump needs a directory.
	dir, root := dumpedModule(t)
	before := tree(t, dir)
	d := newFiles()
	d.Schema = map[string][]byte{"notes.md/old.sql": nil}
	if err := Write(root, "schema", d); err == nil {
		t.Error("a dump into a file as a directory is no error")
	}
	if got := tree(t, dir); !maps.Equal(got, before) {
		t.Errorf("a failed staging: the module became %v, was %v", got, before)
	}
}

// TestWriteNoData: a dump without rows removes those of the old lock and an empty
// directory, and does not touch data/ of a module whose lock has none.
func TestWriteNoData(t *testing.T) {
	_, root := dumpedModule(t)
	if err := root.Remove("data/mine.jsonl"); err != nil {
		t.Fatal(err)
	}
	d := newFiles()
	old := d.Lock.Objects["old"]
	old.InitialData, d.Data = nil, nil
	d.Lock.Objects["old"] = old
	if err := Write(root, "schema", d); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("data"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("data/ stays: %v", err)
	}
	if err := root.Symlink(t.TempDir(), "data"); err != nil {
		t.Fatal(err)
	}
	if err := Write(root, "schema", d); err != nil {
		t.Errorf("data/ of the author: %v", err)
	}
	if err := Write(root, "schema", newFiles()); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("rows through a symbolic link: %v", err)
	}
}

// TestWriteBusy: the staging directory belongs to the writer that created it; a second
// one, at any step of the first, is refused and leaves every file where it is. Of many at
// once, each that succeeds leaves a whole module.
func TestWriteBusy(t *testing.T) {
	dir, root := dumpedModule(t)
	second := func(when string) {
		before := tree(t, dir)
		if err := Write(root, "schema", newFiles()); !errors.Is(err, ErrBusy) {
			t.Errorf("%s: a second dump: %v", when, err)
		}
		if got := tree(t, dir); !maps.Equal(got, before) {
			t.Errorf("%s: the second dump changed %v into %v", when, before, got)
		}
	}
	d := newFiles()
	dirs, err := d.stage(root, "schema")
	if err != nil {
		t.Fatal(err)
	}
	if err := swap(root, dirs, func(from, to string) error {
		second(from)

		return root.Rename(from, to)
	}); err != nil {
		t.Fatal(err)
	}
	second("after the renames")

	dir, root = dumpedModule(t)
	const writers = 8
	errs := make(chan error, writers)
	for range writers {
		go func() { errs <- Write(root, "schema", newFiles()) }()
	}
	done := 0
	for range writers {
		if err := <-errs; err == nil {
			done++
		} else if !errors.Is(err, ErrBusy) {
			t.Errorf("a writer among others: %v", err)
		}
	}
	if done == 0 {
		t.Error("no writer succeeded")
	}
	want := dumpedTree(newFiles())
	if got := tree(t, dir); !maps.Equal(got, want) {
		t.Errorf("after many writers: %v, want %v", got, want)
	}
}

// TestWriteKilled: a process killed after any rename leaves a module that is either
// refused, with the old files in DumpOld, or whole; a second dump refuses it too.
func TestWriteKilled(t *testing.T) {
	type killed struct{}
	// Before the first rename the module is whole, and the next dump still refused.
	dir, root := dumpedModule(t)
	if _, err := newFiles().stage(root, "schema"); err != nil {
		t.Fatal(err)
	}
	if _, err := loader.Load(os.DirFS(dir), loader.Options{}); err != nil {
		t.Errorf("killed while it staged: load: %v", err)
	}
	if err := Write(root, "schema", newFiles()); !errors.Is(err, ErrBusy) {
		t.Errorf("killed while it staged: the next dump: %v", err)
	}
	for step := range 7 {
		dir, root := dumpedModule(t)
		before := tree(t, dir)
		d := newFiles()
		dirs, err := d.stage(root, "schema")
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if _, ok := recover().(killed); !ok {
					t.Error("not killed")
				}
			}()
			n := 0
			_ = swap(root, dirs, func(from, to string) error {
				if n == step {
					panic(killed{})
				}
				n++

				return root.Rename(from, to)
			})
			panic(killed{}) // before the old files are removed
		}()
		if _, err := loader.Load(os.DirFS(dir), loader.Options{}); !errors.Is(err, loader.ErrInterruptedDump) {
			t.Errorf("killed after rename %d: load: %v", step, err)
		}
		if err := Write(root, "schema", newFiles()); !errors.Is(err, ErrBusy) {
			t.Errorf("killed after rename %d: the next dump: %v", step, err)
		}
		left := tree(t, dir)
		for p, s := range before {
			if left[p] != s && left[project.DumpOld+"/"+p] != s {
				t.Errorf("killed after rename %d: %s is lost: %v", step, p, left)
			}
		}
	}
}
