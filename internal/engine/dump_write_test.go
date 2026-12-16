package engine_test

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
	mhproject "github.com/gchernikov/modhouse/internal/project"
)

// TestDumpWritePartialBoundary: a partial dump is merged only into a lock of the same
// migrations; another directory (--out) without a lock gets none that claims them. A
// refused one changes nothing.
func TestDumpWritePartialBoundary(t *testing.T) {
	object := mhproject.LockObject{Kind: "table", File: "t.sql", DDL: "CREATE TABLE t"}
	locked := string((&engine.SchemaLock{Objects: map[string]mhproject.LockObject{"t": object}}).Marshal())
	for name, tc := range map[string]struct {
		lock      string
		migration int64
	}{
		"another migration": {locked, 2},
		"no lock":           {"", 2},
	} {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		if tc.lock != "" {
			if err := root.WriteFile(mhproject.LockFile, []byte(tc.lock), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		d := &engine.Dump{
			Partial: true, Files: []engine.DumpFile{{Path: "u.sql"}},
			Lock: &engine.SchemaLock{Migration: tc.migration},
		}
		if err := d.Write(root, "schema"); !errors.As(err, new(*engine.DumpRefusedError)) {
			t.Errorf("%s: %v", name, err)
		}
		if got, _ := root.ReadFile(mhproject.LockFile); string(got) != tc.lock {
			t.Errorf("%s: the lock became %s", name, got)
		}
		for _, p := range []string{"schema", mhproject.DumpDir} {
			if _, err := root.Stat(p); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: %s is there: %v", name, p, err)
			}
		}
	}
}

// TestDumpWriteReplaces: a full dump replaces the SQL files and keeps the others of the
// schema directory and its hidden folders; nothing of the staging is left. A directory a
// dump left (killed) refuses the next one, which deletes nothing.
func TestDumpWriteReplaces(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for p, c := range map[string]string{
		"schema/old.sql": "x", "schema/README.md": "r", "schema/.keep/a.sql": "k", mhproject.LockFile: "old",
	} {
		if err := root.MkdirAll(path.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := &engine.Dump{Files: []engine.DumpFile{{Path: "sub/t.sql", Content: []byte("t")}}, Lock: &engine.SchemaLock{}}
	if err := d.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"schema/sub/t.sql": "t", "schema/README.md": "r", "schema/.keep/a.sql": "k",
		mhproject.LockFile: string(d.Lock.Marshal()),
	} {
		if got, err := root.ReadFile(p); err != nil || string(got) != want {
			t.Errorf("%s: %q %v", p, got, err)
		}
	}
	for _, p := range []string{"schema/old.sql", mhproject.DumpDir} {
		if _, err := root.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is there: %v", p, err)
		}
	}
	if err := root.MkdirAll(mhproject.DumpOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := d.Write(root, "schema"); !errors.Is(err, engine.ErrDumpBusy) {
		t.Errorf("a dump over a killed one: %v", err)
	}
	if _, err := root.Stat(mhproject.DumpOld); err != nil {
		t.Errorf("the previous files of the killed dump: %v", err)
	}
}
