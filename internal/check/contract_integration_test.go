//go:build integration

package check_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/modtest"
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
		"core/schema/mart/t.sql":               table,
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
			"core/schema/mart/t.sql": "CREATE TABLE IF NOT EXISTS t@on (id UInt64, amount UInt64) " +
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

// TestPublicTested (rule public_tested): in the tests of modhouse check an object of a
// public layer is tested by a contract by its name or by a query of a consumer that reads
// it, as the server logs it (a table under the view the query reads included); one that
// nothing reads fails the step, or warns at level warning.
func TestPublicTested(t *testing.T) {
	t.Parallel()
	c := newConsistencyEnv(t)
	c.opts = append(c.opts,
		engine.WithLayers(engine.Layers{Order: []string{"core", "mart"}, Public: []string{"mart"}}),
		engine.WithRuleLevel("public_tested", engine.LevelError))
	dir := t.TempDir()
	table := func(name string) string {
		return "CREATE TABLE IF NOT EXISTS " + name + "@on (id UInt64) ENGINE = MergeTree ORDER BY id"
	}
	c.write(t, dir, map[string]string{
		"core/schema/mart/m1.sql":              table("m1"),
		"core/schema/mart/m2.sql":              table("m2"),
		"core/schema/mart/m3.sql":              table("m3"),
		"core/schema/mart/vm.sql":              "CREATE OR REPLACE VIEW vm@on AS SELECT id FROM m1",
		"core/migrations/20260101000000_t.sql": "SELECT 1",
		"core/tests/contracts/m2.csv":          "name,type\nid,UInt64\n",
		"core/tests/contracts/app/read_vm.sql": "SELECT id FROM vm WHERE id > {min:UInt64}",
		"core/tests/contracts/app/read_vm.csv": "name,type\nid,UInt64\n",
	})
	c.refresh(t, dir, "")
	run := func() (*check.ProjectReport, error) {
		return (&check.Project{
			Base: os.DirFS(dir), Head: os.DirFS(dir), Options: c.opts, NewDatabase: c.newDB,
		}).Check(t.Context())
	}
	rep, err := run()
	if !errors.Is(err, check.ErrTestsFailed) {
		t.Fatalf("check: %v", err)
	}
	cases := map[string]modtest.Case{}
	for _, m := range rep.Checks[3].Tests.Modules {
		for _, k := range m.Cases {
			cases[k.Name] = k
		}
	}
	for _, name := range []string{"m1", "m2", "vm"} {
		if k, ok := cases["public_tested/"+name]; !ok || k.Failure != "" {
			t.Errorf("public_tested/%s: present %v, %+v", name, ok, k)
		}
	}
	if k := cases["public_tested/m3"]; !strings.Contains(k.Failure, "m3 of a public layer has no contract and no "+
		"contract reads it") {
		t.Errorf("public_tested/m3: %+v", k)
	}
	if k := cases["contract/app/read_vm"]; k.Failure != "" {
		t.Errorf("contract/app/read_vm: %+v", k)
	}

	c.opts = append(c.opts, engine.WithRuleLevel("public_tested", engine.LevelWarning))
	if rep, err = run(); err != nil {
		t.Fatalf("level warning: %v", err)
	}
	for _, m := range rep.Checks[3].Tests.Modules {
		for _, k := range m.Cases {
			if k.Name == "public_tested/m3" && k.Warning == "" {
				t.Errorf("level warning: %+v", k)
			}
		}
	}
}
