package ddl

import (
	"strings"
	"testing"
)

// 26.11+ shows the value of every argument of a call of a parameterised view as
// '[HIDDEN]' (docs/research/SERVER_FACTS.md, "Arguments of parameterised views hidden"):
// HideViewArgs writes them so, whatever the value, in the views of the database only.
func TestHideViewArgs(t *testing.T) {
	params := map[string]bool{"pv": true, "p2": true}
	for _, tc := range []struct{ in, want string }{
		{"SELECT k FROM pv(n = 10)", "SELECT k FROM pv(n = '[HIDDEN]')"},
		{"SELECT k FROM pv(n = -5, s = 'x')", "SELECT k FROM pv(n = '[HIDDEN]', s = '[HIDDEN]')"},
		{"SELECT k FROM pv(n = (2 + 3))", "SELECT k FROM pv(n = '[HIDDEN]')"},
		{"SELECT k FROM pv(a = [1, 2], d = toDate('2026-01-01'))", "SELECT k FROM pv(a = '[HIDDEN]', d = '[HIDDEN]')"},
		{"SELECT k FROM db.pv(n = 10)", "SELECT k FROM db.pv(n = '[HIDDEN]')"},
		{"SELECT k FROM other.pv(n = 10)", "SELECT k FROM other.pv(n = 10)"},
		{"SELECT k FROM `pv`(n = 10)", "SELECT k FROM `pv`(n = '[HIDDEN]')"},
		{"SELECT k FROM `db`.pv(n = 10)", "SELECT k FROM `db`.pv(n = '[HIDDEN]')"},
		{"SELECT k FROM `db.pv`(n = 10)", "SELECT k FROM `db.pv`(n = '[HIDDEN]')"},
		{"SELECT k FROM `other.pv`(n = 10)", "SELECT k FROM `other.pv`(n = 10)"},
		{"SELECT k FROM pv(n = '[HIDDEN]')", "SELECT k FROM pv(n = '[HIDDEN]')"},
		{"SELECT k FROM t WHERE k IN (SELECT k FROM p2(m = 1)) AND x = 3", "SELECT k FROM t WHERE k IN (SELECT k FROM p2(m = '[HIDDEN]')) AND x = 3"},
		{"SELECT k FROM pv(n = (SELECT max(k) FROM p2(m = 1)))", "SELECT k FROM pv(n = '[HIDDEN]')"},
		{"SELECT number FROM numbers(10)", "SELECT number FROM numbers(10)"},
		{"SELECT f(n = 1) FROM t", "SELECT f(n = 1) FROM t"},
	} {
		if got := HideViewArgs(tc.in, "db", params); got != tc.want {
			t.Errorf("HideViewArgs(%s) = %s, want %s", tc.in, got, tc.want)
		}
	}
	if got := HideViewArgs("SELECT k FROM pv(n = 10)", "db", nil); got != "SELECT k FROM pv(n = 10)" {
		t.Errorf("no parameterised view: %s", got)
	}
}

// The arguments of a definition, by view and name, with their values as written.
func TestViewArgValues(t *testing.T) {
	params := map[string]bool{"pv": true, "p2": true}
	got := ViewArgValues("SELECT k FROM db.pv(n = (SELECT max(k) FROM p2(m = 1)), s = 'x') JOIN other.pv(n = 3) USING k",
		"db", params)
	want := []string{"pv(n = (SELECT max(k) FROM p2(m = 1)))", "pv(s = 'x')", "p2(m = 1)"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A schema.lock entry or a release that hides the arguments of a parameterised view
// matches a text that shows them, whatever the values; two texts that show them are
// compared with their values.
func TestSameHidesViewArgs(t *testing.T) {
	k := &Canonicalizer{DB: "db", Parameterized: map[string]bool{"pv": true}}
	rmv := func(arg string) string {
		return "CREATE MATERIALIZED VIEW r REFRESH EVERY 1 HOUR TO out AS SELECT k FROM pv(n = " + arg + ")"
	}
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{rmv("10"), rmv("'[HIDDEN]'"), true},
		{rmv("'[HIDDEN]'"), rmv("-5"), true},
		{rmv("(2 + 3)"), rmv("'[HIDDEN]'"), true},
		{rmv("10"), rmv("20"), false},
		{rmv("'[HIDDEN]'") + " WHERE k > 1", rmv("10") + " WHERE k > 2", false},
	} {
		if got, err := k.Same(t.Context(), tc.a, tc.b); err != nil && tc.same || got != tc.same {
			t.Errorf("Same(%s, %s) = %v, %v; want %v", tc.a, tc.b, got, err, tc.same)
		}
	}
}

// A hidden argument of a parameterised view of the graph gets the default value of the
// type of its parameter; a view the graph does not know leaves the SELECT unprobed.
func TestWithViewArgValues(t *testing.T) {
	g := &Graph{Database: "db", Objects: map[string]*Object{
		"pv": {Name: "pv", Params: map[string]string{"n": "UInt64", "e": "Enum8('a' = 1)"}},
		"t":  {Name: "t"},
	}}
	got, ok := g.WithViewArgValues("SELECT k FROM pv(n = '[HIDDEN]', e = '[HIDDEN]')")
	want := "SELECT k FROM pv(n = defaultValueOfTypeName('UInt64'), e = defaultValueOfTypeName('Enum8(\\'a\\' = 1)'))"
	if !ok || got != want {
		t.Errorf("got %s, %v; want %s", got, ok, want)
	}
	if got, ok := g.WithViewArgValues("SELECT k FROM pv(n = 10)"); !ok || got != "SELECT k FROM pv(n = 10)" {
		t.Errorf("a shown argument: %s, %v", got, ok)
	}
	if _, ok := g.WithViewArgValues("SELECT k FROM pv(x = '[HIDDEN]')"); ok {
		t.Error("an argument of no parameter got a value")
	}
	if _, ok := g.WithViewArgValues("SELECT k FROM other.pv(n = '[HIDDEN]')"); ok {
		t.Error("a hidden argument of a view of another database was left for DESCRIBE")
	}
	sel := "SELECT k FROM remote('h', db, t, 'u', '[HIDDEN]')"
	if got, ok := g.WithViewArgValues(sel); !ok || got != sel {
		t.Errorf("a hidden password is no argument of a view: %s, %v", got, ok)
	}
}
