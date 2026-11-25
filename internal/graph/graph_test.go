package graph

import (
	"errors"
	"reflect"
	"testing"
)

func TestSort(t *testing.T) {
	g := Graph{
		"reports":  {"core"},
		"billing":  {"reports", "core"},
		"crm_sync": {"reports"},
		"core":     nil,
		"alpha":    nil,
	}
	got, err := g.Sort()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"alpha", "core", "reports", "billing", "crm_sync"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSortIgnoresUnknownAndDuplicates(t *testing.T) {
	got, err := Graph{"b": {"a", "a", "zzz"}, "a": nil}.Sort()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSortCycle(t *testing.T) {
	_, err := Graph{"a": {"b"}, "b": {"c"}, "c": {"a"}, "d": nil}.Sort()
	var ce *CycleError
	if !errors.As(err, &ce) {
		t.Fatalf("expected CycleError, got %v", err)
	}
	if want := []string{"a", "b", "c", "a"}; !reflect.DeepEqual(ce.Path, want) {
		t.Fatalf("path %v, want %v", ce.Path, want)
	}
}

func TestProblems(t *testing.T) {
	g := Graph{"a": {"a"}, "b": {"x", "c"}, "c": {"b"}}
	problems := g.Problems()
	msgs := make([]string, 0, len(problems))
	for _, e := range problems {
		msgs = append(msgs, e.Error())
	}
	want := []string{
		"b depends on unknown module x",
		"dependency cycle: a -> a",
		"dependency cycle: b -> c -> b",
	}
	if !reflect.DeepEqual(msgs, want) {
		t.Fatalf("got %q\nwant %q", msgs, want)
	}
}

func TestClosure(t *testing.T) {
	g := Graph{"a": nil, "b": {"a"}, "c": {"b", "unknown"}, "d": nil}
	got := g.Closure("c", "nope")
	if want := map[string]bool{"a": true, "b": true, "c": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	got = g.Dependents("b", "nope")
	if want := map[string]bool{"b": true, "c": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dependents: got %v, want %v", got, want)
	}
}
