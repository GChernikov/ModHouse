package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	mhproject "github.com/gchernikov/modhouse/internal/project"
)

// The code of each refusal is part of the JSON contract (docs/spec/OUTPUT.md, "Error codes"),
// and its message names what it refuses: the refusals no test of a run reaches.
func TestRefusals(t *testing.T) {
	for _, tc := range []struct {
		err        error
		code, name string
	}{
		{&engine.PreconditionError{Name: "no_writes"}, "adopt_refused", "no_writes"},
		{&engine.MissingObjectsError{Objects: []string{"core/orders"}}, "adopt_refused", "core/orders"},
		{&engine.NotAdoptableError{Migrations: []string{"core"}}, "adopt_refused", "core"},
		{&engine.NotAdoptableError{Installed: []string{"core"}}, "adopt_refused", "already installed"},
		{&engine.NotAppliedError{Version: 20260101000000}, "rollback_refused", "20260101000000"},
		{&engine.MissingFileError{Module: "core", Version: 20260101000000}, "rollback_refused", "20260101000000"},
		{&engine.TargetError{Version: 20260101000000, Module: "core"}, "target_refused", "20260101000000"},
		{&engine.BootstrapOverError{
			Lock: &engine.SchemaLockError{Mismatched: []string{"core/orders"}}, Unknown: []string{"old"},
		}, "schema_differs", "core/orders"},
		{&engine.GraphError{Problems: []engine.GraphProblem{{Object: "mv", Text: "x"}}}, "graph_invalid", "mv"},
		{&engine.ProvenanceError{Problems: []engine.ProvenanceProblem{{Object: "t"}}}, "refresh_refused", "t"},
		{&engine.BaseRefError{Problems: []string{"no base"}}, "refresh_refused", "no base"},
		{&engine.UnmodeledError{Problems: []string{"orders"}}, "refresh_refused", "orders"},
	} {
		if got := errcode.Code(tc.err); got != tc.code {
			t.Errorf("%T: code %s, want %s", tc.err, got, tc.code)
		}
		if msg := tc.err.Error(); !strings.Contains(msg, tc.name) {
			t.Errorf("%T: %q does not name %s", tc.err, msg, tc.name)
		}
	}
}

// A partial dump keeps the other files and merges its objects into the existing
// schema.lock; a full dump replaces both.
func TestDumpWrite(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	schema, lockPath := filepath.Join(dir, "schema"), filepath.Join(dir, "schema.lock")
	entry := func(ddl string) mhproject.LockObject {
		return mhproject.LockObject{Kind: "table", File: "x.sql", DDL: ddl}
	}
	full := &engine.Dump{
		Files: []engine.DumpFile{{Path: "a.sql", Content: []byte("a")}, {Path: "b.sql", Content: []byte("b")}},
		Lock:  &engine.SchemaLock{Objects: map[string]mhproject.LockObject{"a": entry("A"), "b": entry("B")}},
	}
	if err := full.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	partial := &engine.Dump{
		Partial: true, Files: []engine.DumpFile{{Path: "b.sql", Content: []byte("b2")}},
		Lock: &engine.SchemaLock{ServerVersion: "26.10", Objects: map[string]mhproject.LockObject{"b": entry("B2")}},
	}
	if err := partial.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	l, err := mhproject.ParseLock(data)
	if err != nil {
		t.Fatal(err)
	}
	if l.Objects["a"].DDL != "A" || l.Objects["b"].DDL != "B2" || l.ServerVersion != "26.10" {
		t.Errorf("merged lock: %+v", l)
	}
	if _, err := os.Stat(filepath.Join(schema, "a.sql")); err != nil {
		t.Errorf("a partial dump removed a.sql: %v", err)
	}
	if err := full.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(schema, "b.sql")); string(b) != "b" {
		t.Errorf("b.sql after a full dump: %q", b)
	}
}

func TestDumpRequiresOrdinaryOutputPaths(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"schema", "schema.lock"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.Symlink(".", filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Close() })
			dump := &engine.Dump{Lock: &engine.SchemaLock{}}
			if err := dump.Write(root, "schema"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
				t.Errorf("expected an output path diagnostic for %s, got %v", name, err)
			}
		})
	}
}
