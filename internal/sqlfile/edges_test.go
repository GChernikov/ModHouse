package sqlfile

import (
	"fmt"
	"testing"
)

// Edge cases a run of mutations found untested (docs/ROADMAP.md, RF0): each assertion
// fails when its condition is inverted.
func TestEdges(t *testing.T) {
	refs := func(q string) string { return fmt.Sprint(ScanRefs(q).Refs) }
	for q, want := range map[string]string{
		// 25.8 prints a qualified call of a parameterised view as one quoted name.
		"SELECT * FROM `db.pv`(x = 1)": "[{db pv ref 1 false}]",
		// A quoted alias is skipped like a bare one; a clause word is no alias.
		"SELECT * FROM t `x` JOIN u ON 1": "[{ t ref 1 false} { u ref 1 false}]",
		"SELECT * FROM t JOIN u ON 1":     "[{ t ref 1 false} { u ref 1 false}]",
	} {
		if got := refs(q); got != want {
			t.Errorf("%s: refs %s, want %s", q, got, want)
		}
	}
	for _, v := range []string{".x", "x."} {
		if db, name := splitName(v); db != "" || name != v {
			t.Errorf("splitName(%q) = %q, %q", v, db, name)
		}
	}
	for q, want := range map[string]bool{
		"CREATE OR REPLACE FUNCTION f AS x -> x": true, "CREATE FUNCTION f AS x -> x": false,
	} {
		if c, ok := ParseCreateOf(Statements(q)[0], "f"); !ok || c.OrReplace != want {
			t.Errorf("%s: %+v", q, c)
		}
	}
	if a, ok := ParseAlter(Statements("ALTER TABLE t ON CLUSTER c ADD COLUMN x UInt8")[0]); !ok ||
		len(a.Actions) != 1 || a.Actions[0].Verb != "ADD" || a.Actions[0].Name != "x" {
		t.Errorf("ALTER … ON CLUSTER: %+v", a)
	}
	// A mutation after ON CLUSTER does not change the definition.
	trace := history([]Script{{Path: "m.sql", Raw: "CREATE TABLE t (a UInt8) ENGINE = Memory;\n" +
		"ALTER TABLE t ON CLUSTER c DELETE WHERE 1;\n"}})
	if o := trace["t"]; !o.Touched || o.LastAlter != nil {
		t.Errorf("ALTER … ON CLUSTER … DELETE: %+v", o)
	}
	if n := Statements("SELECT\n1")[0].EndLine(); n != 2 {
		t.Errorf("EndLine %d", n)
	}
	if !bare("Orders_2") || bare("a-b") {
		t.Error("bare")
	}
	if errs := MarkerErrors("-- + goose Up\nSELECT 1;\n"); len(errs) != 1 {
		t.Errorf("a space after + of goose: %v", errs)
	}
}
