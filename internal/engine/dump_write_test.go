package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gchernikov/modhouse/internal/project"
)

// TestWriteLeavesUnchangedFiles: a file that has its content already is not written again
// (its permissions stay), another is, and one of no object is removed.
func TestWriteLeavesUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema := filepath.Join(dir, "schema")
	if err := os.MkdirAll(schema, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"same.sql", "new.sql", "gone.sql"} {
		if err := os.WriteFile(filepath.Join(schema, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := &Dump{Lock: &project.Lock{Version: project.LockVersion}, Files: []DumpFile{
		{Path: "same.sql", Content: []byte("old")}, {Path: "new.sql", Content: []byte("new")},
	}}
	if err := d.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(schema, "same.sql")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("same.sql: %v %v", info, err)
	}
	if b, err := os.ReadFile(filepath.Join(schema, "new.sql")); err != nil || string(b) != "new" {
		t.Errorf("new.sql: %s %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(schema, "gone.sql")); !os.IsNotExist(err) {
		t.Errorf("gone.sql: %v", err)
	}
}
