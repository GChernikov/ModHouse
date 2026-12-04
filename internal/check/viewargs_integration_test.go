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
// databases of check consistency, compared from the statements each install ran
// (engine.CheckViewArgs): a change without a migration and a schema not refreshed after
// one are differences, also of a String argument the server would take '[HIDDEN]' for;
// a change of formatting is none; an object defined by MODIFY QUERY cannot be compared
// where the server hides its arguments, and check consistency says so.
func TestConsistencyViewArgs(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	base := t.TempDir()
	c.write(t, base, map[string]string{
		"core/schema/01_table/t.sql":   "CREATE TABLE IF NOT EXISTS t@on (k UInt64, s String) ENGINE = MergeTree ORDER BY k",
		"core/schema/01_table/out.sql": "CREATE TABLE IF NOT EXISTS out@on (k UInt64) ENGINE = MergeTree ORDER BY k",
		"core/schema/02_view/pv.sql":   "CREATE OR REPLACE VIEW pv@on AS SELECT k FROM t WHERE k < {n:UInt64}",
		"core/schema/02_view/ps.sql":   "CREATE OR REPLACE VIEW ps@on AS SELECT k FROM t WHERE s = {s:String}",
		"core/schema/03_view/c.sql":    "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 10)",
		"core/schema/03_view/cs.sql":   "CREATE OR REPLACE VIEW cs@on AS SELECT k FROM ${CH_DB}.ps(s = 'x')",
		"core/schema/04_mv/m.sql": "CREATE MATERIALIZED VIEW IF NOT EXISTS m@on TO out AS " +
			"SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.pv(n = 10))",
		"core/migrations/20260101000000_init.sql": "SELECT 1",
	})
	c.refresh(t, base, "")
	db := chtest.Database(t, c.env)
	hides := !server.Older(chtest.Scalar[string](t, db, "SELECT version()"), "26.11")
	head := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(base)); err != nil {
			t.Fatal(err)
		}
		c.write(t, dir, files)

		return dir
	}
	migration := map[string]string{
		"core/migrations/20260102000000_arg.sql": "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 20)",
	}
	for _, tc := range []struct {
		name    string
		files   map[string]string
		refresh bool
		want    string // a problem of core; "" passes
	}{
		{"schema edited, no migration", map[string]string{
			"core/schema/03_view/c.sql": "CREATE OR REPLACE VIEW c@on AS SELECT k FROM ${CH_DB}.pv(n = 20)",
		}, false, "n = 20"},
		{"string argument edited, no migration", map[string]string{
			"core/schema/03_view/cs.sql": "CREATE OR REPLACE VIEW cs@on AS SELECT k FROM ${CH_DB}.ps(s = 'y')",
		}, false, "s = 'y'"},
		{"migration, stale schema", migration, false, "n = 20"},
		{"migration and schema refresh", migration, true, ""},
		{"formatting and comments", map[string]string{
			"core/schema/03_view/c.sql": "CREATE OR REPLACE VIEW c@on AS -- below ten\nSELECT k FROM ${CH_DB}.pv( n=10 )",
		}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := head(t, tc.files)
			if tc.refresh {
				c.refresh(t, h, base)
			}
			got := problems(c.check(t, base, h))["core"]
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Errorf("want %q, got %q", tc.want, got)
			}
		})
	}
	t.Run("MODIFY QUERY", func(t *testing.T) {
		t.Parallel()
		h := head(t, map[string]string{
			"core/migrations/20260102000000_query.sql": "ALTER TABLE m@on MODIFY QUERY " +
				"SELECT k FROM t WHERE k IN (SELECT k FROM ${CH_DB}.pv(n = 10))",
		})
		got := problems(c.check(t, base, h))["core"]
		switch {
		case hides && !strings.Contains(got, "MODIFY QUERY") && !strings.Contains(got, "not a full CREATE"):
			t.Errorf("an object defined by MODIFY QUERY is not said unverified: %q", got)
		case !hides && got != "":
			t.Errorf("MODIFY QUERY of the same query: %q", got)
		}
	})
}
