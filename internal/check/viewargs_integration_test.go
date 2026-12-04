//go:build integration

package check_test

import (
	"os"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/server"
)

// The arguments of the calls of parameterised views, which 26.11+ hides on both
// databases of check consistency, are not compared there, as a hidden password: a
// change of one passes with the warning hidden_view_args, which leaves the module
// consistent; a server that shows them (before 26.11) compares them.
func TestConsistencyHiddenViewArgs(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	base := t.TempDir()
	c.write(t, base, map[string]string{
		"core/schema/01_table/t.sql":              "CREATE TABLE IF NOT EXISTS t@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"core/schema/02_view/pv.sql":              "CREATE OR REPLACE VIEW pv@on AS SELECT k FROM t WHERE k < {n:UInt64}",
		"core/schema/03_view/c.sql":               "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 10)",
		"core/migrations/20260101000000_init.sql": "SELECT 1",
	})
	c.refresh(t, base, "")
	head := t.TempDir()
	if err := os.CopyFS(head, os.DirFS(base)); err != nil {
		t.Fatal(err)
	}
	c.write(t, head, map[string]string{
		"core/schema/03_view/c.sql": "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 20)",
	})
	hides := !server.Older(chtest.Scalar[string](t, chtest.Database(t, c.env), "SELECT version()"), "26.11")
	rep := c.check(t, base, head)
	m := rep.Modules[0]
	warnings := strings.Join(m.Warnings(), "\n")
	switch {
	case hides && (!rep.OK() || !strings.Contains(warnings, "not compared: c")):
		t.Errorf("hidden arguments: OK %v, problems %q, warnings %q", rep.OK(), m.Problems(), warnings)
	case !hides && (rep.OK() || !strings.Contains(strings.Join(m.Problems(), "\n"), "pv(n = 20)")):
		t.Errorf("shown arguments: OK %v, problems %q", rep.OK(), m.Problems())
	}
}
