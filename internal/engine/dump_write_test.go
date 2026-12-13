package engine

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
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
	lock := &SchemaLock{Version: project.LockVersion, ServerVersion: "1", Objects: map[string]project.LockObject{}}
	for p, s := range map[string]string{
		"module.yaml": "", "schema/a/old.sql": "old", "schema/gone/gone.sql": "gone", "schema/notes.md": "notes",
		"schema.lock": string(lock.Marshal()),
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

func newDump() *Dump {
	return &Dump{
		Files: []DumpFile{{Object: "old", Path: "a/old.sql", Content: []byte("new")}},
		Lock: &SchemaLock{
			Version: project.LockVersion, ServerVersion: "2",
			Objects: map[string]project.LockObject{"old": {Kind: "table", File: "a/old.sql", DDL: "CREATE TABLE old"}},
		},
	}
}

// TestDumpWriteReplaces: a full dump replaces the SQL files and the lock, keeps the
// other files of the directory and leaves nothing behind; also after a dump that was
// stopped before its first rename.
func TestDumpWriteReplaces(t *testing.T) {
	dir, root := dumpedModule(t)
	if err := root.MkdirAll(stagedSchema+"/half", 0o755); err != nil {
		t.Fatal(err)
	}
	d := newDump()
	if err := d.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"module.yaml": "", "schema/a/old.sql": "new", "schema/notes.md": "notes", "schema.lock": string(d.Lock.Marshal()),
	}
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

// TestDumpWriteFailure: an error at any step leaves the module as it was.
func TestDumpWriteFailure(t *testing.T) {
	boom := errors.New("disk full")
	for step := 1; step <= 4; step++ {
		dir, root := dumpedModule(t)
		before := tree(t, dir)
		if err := newDump().stage(root, "schema", []byte("new lock")); err != nil {
			t.Fatal(err)
		}
		n := 0
		err := swapDump(root, "schema", func(from, to string) error {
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
	d := newDump()
	d.Files[0].Path = "notes.md/old.sql"
	if err := d.Write(root, "schema"); err == nil {
		t.Error("a dump into a file as a directory is no error")
	}
	if got := tree(t, dir); !maps.Equal(got, before) {
		t.Errorf("a failed staging: the module became %v, was %v", got, before)
	}
}

// TestDumpWriteKilled: a process killed after any rename leaves a module that is either
// refused, with the old files in DumpOld, or whole; a second dump refuses it too.
func TestDumpWriteKilled(t *testing.T) {
	type killed struct{}
	for step := range 5 {
		dir, root := dumpedModule(t)
		before := tree(t, dir)
		d := newDump()
		if err := d.stage(root, "schema", d.Lock.Marshal()); err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if _, ok := recover().(killed); !ok {
					t.Error("not killed")
				}
			}()
			n := 0
			_ = swapDump(root, "schema", func(from, to string) error {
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
		if err := newDump().Write(root, "schema"); !errors.Is(err, fs.ErrExist) {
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
