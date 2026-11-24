//go:build integration

package check_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
)

// TestPublicContract (rule public_contract): with the rule on, check consistency reports
// a column of a public object dropped and a type changed since the base, read from
// system.columns of the base installed before the migrations of head; a change listed in
// allow passes, a level warning reports without failing, and a migration marked
// breaking for the object allows anything.
func TestPublicContract(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	c.opts = append(c.opts,
		engine.WithLayers(engine.Layers{Order: []string{"core", "mart"}, Public: []string{"mart"}}),
		engine.WithRuleLevel("public_contract", engine.LevelError))
	table := "CREATE TABLE IF NOT EXISTS t@on (id UInt64, name String, amount UInt32) ENGINE = MergeTree ORDER BY id"
	base := t.TempDir()
	c.write(t, base, map[string]string{
		"core/module.yaml":                     "layer: mart\n",
		"core/schema/t.sql":                    table,
		"core/migrations/20260101000000_t.sql": "SELECT 1",
	})
	c.refresh(t, base, "")
	head := func(migration string) string {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(base)); err != nil {
			t.Fatal(err)
		}
		c.write(t, dir, map[string]string{
			"core/migrations/20260102000000_narrow.sql": migration,
			"core/schema/t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64, amount UInt64) " +
				"ENGINE = MergeTree ORDER BY id",
		})
		c.refresh(t, dir, base)

		return dir
	}
	change := "ALTER TABLE t@on DROP COLUMN IF EXISTS name;\nALTER TABLE t@on MODIFY COLUMN amount UInt64;\n"

	got := problems(c.check(t, base, head(change)))["core"]
	for _, want := range []string{
		"public contract: public object t: column name (String) is dropped or renamed",
		"public contract: public object t: column amount changes type UInt32 → UInt64",
		"-- +modhouse breaking t: <reason>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in\n%s", want, got)
		}
	}

	saved := c.opts
	c.opts = append(slices.Clone(saved),
		engine.WithRuleParams("public_contract", map[string]any{"allow": []any{"UInt32 -> UInt64"}}))
	got = problems(c.check(t, base, head(change)))["core"]
	c.opts = saved
	if strings.Contains(got, "amount") || !strings.Contains(got, "column name") {
		t.Errorf("allow: %s", got)
	}

	// Level warning: reported, the module stays consistent.
	c.opts = append(slices.Clone(saved), engine.WithRuleLevel("public_contract", engine.LevelWarning))
	rep := c.check(t, base, head(change))
	c.opts = saved
	if !rep.OK() || len(rep.Modules[0].Warnings()) != 2 {
		t.Errorf("warning: OK %v, warnings %q", rep.OK(), rep.Modules[0].Warnings())
	}

	if got := problems(c.check(t, base, head("-- +modhouse breaking t: the name moves to a dictionary\n"+change)))["core"]; got != "" {
		t.Errorf("marked breaking: %s", got)
	}
}
