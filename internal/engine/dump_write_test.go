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

// TestDumpWriteReplaces: a dump replaces the SQL files and keeps the others of the
// schema directory and its hidden folders.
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
	for _, p := range []string{"schema/old.sql"} {
		if _, err := root.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is there: %v", p, err)
		}
	}
}
