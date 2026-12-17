package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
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
