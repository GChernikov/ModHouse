package modhouse

import (
	"reflect"
	"testing"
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
