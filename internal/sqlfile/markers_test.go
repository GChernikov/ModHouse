package sqlfile

import (
	"reflect"
	"strings"
	"testing"
)

// Every misspelling of a marker found by the review ran the statements of Down as Up.
func TestMarkerErrorsMisspelled(t *testing.T) {
	for _, marker := range []string{
		"-- +goose Dwon",
		"-- +Goose Down",
		"-- + goose Down",
		"-- goose Down",
		"-- modhouse down",
		"# +goose Down",
		"/* +goose Down */",
		"// +modhouse down",
		"-- +MODHOUSE down",
		"-- +modhouse dwon",
		"-- +modhouse",
		"-- +goose",
		"-- +modhouse statement",
		"-- +modhouse statement start",
	} {
		src := "CREATE TABLE t (x UInt8) ENGINE = Memory;\n" + marker + "\nDROP TABLE t;\n"
		errs := MarkerErrors(src)
		if len(errs) != 1 || errs[0].Line != 2 {
			t.Errorf("%q: %+v", marker, errs)
		}
	}
}

func TestMarkerErrorsWellFormed(t *testing.T) {
	for _, src := range []string{
		"-- +goose Up\nSELECT 1;\n-- +goose StatementBegin\nSELECT 2;\n-- +goose StatementEnd\n-- +goose Down\nSELECT 3;",
		"-- +goose up\nSELECT 1;\n-- +goose down\nSELECT 3;",
		"-- +goose ENVSUB ON\nSELECT 1;",
		"-- +goose NO TRANSACTION\n-- +goose Up\nSELECT 1;",
		"-- +modhouse up\nSELECT 1;\n-- +modhouse statement begin\nSELECT 2;\n-- +modhouse statement end\n" +
			"-- +modhouse down\nSELECT 3;",
		"-- +modhouse alias 001_init.sql\n-- +goose Up\nSELECT 1;",
		"-- +modhouse breaking v: the reason\nSELECT 1;",
		// ordinary text that contains the words
		"-- the goose down migration of the old tool\nSELECT 1;",
		"-- see +goose docs for Down\nSELECT 1;",
		"/* this was written for goose */ SELECT 1;",
		"SELECT '-- +goose Dwon';",
		"SELECT 1; -- goose up and down",
	} {
		if errs := MarkerErrors(src); len(errs) != 0 {
			t.Errorf("%q: %+v", src, errs)
		}
	}
}

func TestMarkerErrorsStructure(t *testing.T) {
	for _, tc := range []struct {
		src, want string
	}{
		{"-- +goose Up\nSELECT 1;\n-- +modhouse down\nSELECT 2;", "one family"},
		{"-- +modhouse statement begin\nSELECT 1;", "without statement end"},
		{"SELECT 1;\n-- +modhouse statement end", "without statement begin"},
		{"-- +modhouse statement begin\n-- +modhouse down\nSELECT 1;\n-- +modhouse statement end", "inside a block"},
	} {
		errs := MarkerErrors(tc.src)
		if len(errs) != 1 || !strings.Contains(errs[0].Message, tc.want) {
			t.Errorf("%q: %+v, want %q", tc.src, errs, tc.want)
		}
	}
}

func TestStatementsModhouseSections(t *testing.T) {
	src := "-- +modhouse up\nCREATE TABLE a (x UInt8) ENGINE = Memory;\n-- +modhouse statement begin\n" +
		"INSERT INTO a VALUES (1); INSERT INTO a VALUES (2);\n-- +modhouse statement end\n" +
		"-- +modhouse down\nDROP TABLE a"
	stmts := Statements(src)
	if len(stmts) != 3 || stmts[0].Section != Up || stmts[1].Section != Up || stmts[2].Section != Down {
		t.Fatalf("got %+v", stmts)
	}
	if got := stmts[1].Text(); !strings.Contains(got, "; INSERT") {
		t.Fatalf("block: %q", got)
	}
	if !HasDown(src) {
		t.Fatal("no Down")
	}
}

func TestSameStatements(t *testing.T) {
	const base = "-- +goose Up\nALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt8;\n-- +goose Down\nALTER TABLE t DROP COLUMN IF EXISTS x;\n"
	for _, tc := range []struct {
		name, other string
		same        bool
	}{
		{"identical", base, true},
		{"a comment", "-- why\n" + base + "-- end\n", true},
		{"whitespace", "-- +goose Up\nALTER  TABLE t\n  ADD COLUMN IF NOT EXISTS x UInt8\n-- +goose Down\nALTER TABLE t DROP COLUMN IF EXISTS x", true},
		{"the markers of modhouse", "-- +modhouse up\nALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt8;\n-- +modhouse down\nALTER TABLE t DROP COLUMN IF EXISTS x;\n", true},
		{"one token", "-- +goose Up\nALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt16;\n-- +goose Down\nALTER TABLE t DROP COLUMN IF EXISTS x;\n", false},
		{"the case of a keyword", "-- +goose Up\nalter TABLE t ADD COLUMN IF NOT EXISTS x UInt8;\n-- +goose Down\nALTER TABLE t DROP COLUMN IF EXISTS x;\n", false},
		{"a statement moved to Down", "ALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt8;\n-- +goose Down\n-- +goose Up\nALTER TABLE t DROP COLUMN IF EXISTS x;\n", false},
		{"Down removed", "ALTER TABLE t ADD COLUMN IF NOT EXISTS x UInt8;\n", false},
		{"an alias added", "-- +modhouse alias 001_x.sql\n" + base, false},
		{"an exception added", strings.Replace(base, "ALTER", "-- +modhouse allow idempotent_ddl: why\nALTER", 1), true},
		{"a string literal", strings.Replace(base, "UInt8", "UInt8 DEFAULT 'a b'", 1), false},
	} {
		if got := SameStatements(base, tc.other); got != tc.same {
			t.Errorf("%s: SameStatements = %v", tc.name, got)
		}
	}
}

// TestParseAllow: the rules and the reason of an exception; it belongs to the statement
// after it.
func TestParseAllow(t *testing.T) {
	src := "-- +modhouse allow a, b : the reason: with a colon\nSELECT 1;\n-- +modhouse ALLOW c\nSELECT 2;\n" +
		"SELECT 3 -- +modhouse allow d: inside\n;"
	st := Statements(src)
	if len(st) != 3 {
		t.Fatalf("statements %d", len(st))
	}
	want := Allow{Rules: []string{"a", "b"}, Reason: "the reason: with a colon", Line: 1}
	if len(st[0].Allow) != 1 || !reflect.DeepEqual(st[0].Allow[0], want) {
		t.Errorf("first: %+v", st[0].Allow)
	}
	if len(st[1].Allow) != 1 || st[1].Allow[0].Rules != nil || st[1].Allow[0].Reason != "" {
		t.Errorf("without a colon: %+v", st[1].Allow)
	}
	if len(st[2].Allow) != 0 {
		t.Errorf("inside a statement: %+v", st[2].Allow)
	}
}
