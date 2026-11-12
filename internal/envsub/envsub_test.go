package envsub

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestScan(t *testing.T) {
	src := "a ${HOST}\n$${NOT} ${lower} ${A_1}\n${X:-1} ${UNTERMINATED\n${}"
	got := Scan(src)
	want := []Placeholder{
		{Name: "HOST", Line: 1, Valid: true},
		{Name: "lower", Line: 2},
		{Name: "A_1", Line: 2, Valid: true},
		{Name: "X:-1", Line: 3},
		{Name: "${UNTERMINATED", Line: 3},
		{Name: "", Line: 4},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Scan:\n got %+v\nwant %+v", got, want)
	}
}

func TestExpand(t *testing.T) {
	vars := MapLookup(map[string]string{"HOST": "ch", "EMPTY": ""})

	got, err := Expand("h=${HOST} e='${EMPTY}' lit=$${HOST}\n", vars)
	if err != nil {
		t.Fatal(err)
	}
	if want := "h=ch e='' lit=${HOST}\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestExpandErrors(t *testing.T) {
	_, err := Expand("${MISSING}\n${bad} ${A:-x}", MapLookup(nil))
	if err == nil {
		t.Fatal("expected error")
	}

	var all []*Error
	for _, e := range unwrapAll(err) {
		var ee *Error
		if errors.As(e, &ee) {
			all = append(all, ee)
		}
	}
	want := []*Error{
		{Name: "MISSING", Line: 1},
		{Name: "bad", Line: 2, Malformed: true},
		{Name: "A:-x", Line: 2, Malformed: true},
	}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("errors:\n got %+v\nwant %+v", all, want)
	}
	if !strings.Contains(err.Error(), "variable ${MISSING} is not defined") {
		t.Fatalf("message: %v", err)
	}
}

func TestExpandUnterminated(t *testing.T) {
	_, err := Expand("SELECT 1 -- ${FOO\n", MapLookup(nil))
	if err == nil || !strings.Contains(err.Error(), "malformed placeholder ${FOO:") {
		t.Fatalf("message: %v", err)
	}
}

func unwrapAll(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		return j.Unwrap()
	}

	return []error{err}
}
