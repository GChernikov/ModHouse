package engine

import (
	"reflect"
	"testing"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// TestDiffFires: a view of both databases that fires on other tables differs, in any
// order of the tables; a view of one database only is left to OnlySource / OnlyTarget.
func TestDiffFires(t *testing.T) {
	src := map[string][]string{"mv": {"orders"}, "mv2": {"b", "a"}, "gone": {"x"}}
	tgt := map[string][]string{"mv2": {"a", "b"}, "new": {"y"}, "mv3": {"t"}}
	both := func(v string) bool { return v != "gone" && v != "new" }
	got := diffFires(src, tgt, both)
	want := []FiresDiff{
		{View: "mv", Source: []string{"orders"}, Target: []string{}},
		{View: "mv3", Source: []string{}, Target: []string{"t"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// An object dumped from the server with an argument of a parameterised view hidden is
// refused also when no statement of the history defined it: a String parameter takes
// '[HIDDEN]' as a value, so no proof would fail on its file.
func TestHiddenViewArgWithoutOrigin(t *testing.T) {
	pv := &provenance{origins: map[string]*sqlfile.Origin{}}
	pv.hiddenViewArg("g", "c")
	if len(pv.problems) != 1 {
		t.Fatalf("problems: %+v", pv.problems)
	}
	if got := pv.problems[0].String(); got != "g/c: "+pv.problems[0].Reason {
		t.Errorf("problem without a statement: %s", got)
	}
}

// A touched object is regenerated from history regardless of what its old lock says.
// No Engine or Canonicalizer is needed to reject this shortcut.
func TestUnchangedSkipsTouchedObject(t *testing.T) {
	for _, scripts := range [][]sqlfile.Script{
		{{Raw: "CREATE TABLE t (id UInt64) ENGINE = Memory"}},
		{
			{Schema: true, Raw: "CREATE TABLE t (id UInt64) ENGINE = Memory"},
			{Raw: "ALTER TABLE t ADD COLUMN x UInt8"},
		},
	} {
		pv := &provenance{scripts: scripts, origins: sqlfile.History(scripts).Origins}
		m := &Module{Lock: &project.Lock{Objects: map[string]project.LockObject{
			"t": {DDL: "CREATE TABLE t (id UInt64) ENGINE = Memory"},
		}}}
		if _, ok := (&Engine{}).unchanged(t.Context(), nil, pv, m, &File{}, "t", ""); ok {
			t.Fatal("a touched object kept its old lock")
		}
	}
}
