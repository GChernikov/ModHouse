package sqlfile

import (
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
