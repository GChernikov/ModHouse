package engine_test

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
	mhproject "github.com/gchernikov/modhouse/internal/project"
)

// TestDumpWritePartialBoundary: a partial dump is merged only into a lock of the same
// migrations and without rows; another directory (--out) without a lock gets none that
// claims them. A refused one changes nothing.
func TestDumpWritePartialBoundary(t *testing.T) {
	object := mhproject.LockObject{Kind: "table", File: "t.sql", DDL: "CREATE TABLE t"}
	withRows := object
	withRows.InitialData = &mhproject.InitialData{Rows: 1, SHA256: "x"}
	locked := func(o mhproject.LockObject) string {
		return string((&engine.SchemaLock{Objects: map[string]mhproject.LockObject{"t": o}}).Marshal())
	}
	for name, tc := range map[string]struct {
		lock      string
		migration int64
	}{
		"another migration": {locked(object), 2},
		"a lock with rows":  {locked(withRows), 0},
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
