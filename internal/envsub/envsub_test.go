package envsub

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestScan(t *testing.T) {
	src := "a ${HOST}\n$${NOT} ${shop.t-2E1.engine.0} ${A_1}\n${X:-1} ${UNTERMINATED\n${}"
	got := Scan(src)
	want := []Placeholder{
		{Name: "HOST", Line: 1, Valid: true},
		{Name: "shop.t-2E1.engine.0", Line: 2, Valid: true},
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
	_, err := Expand("${MISSING}\n${a b} ${A:-x}", MapLookup(nil))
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
		{Name: "a b", Line: 2, Malformed: true},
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

// TestName: every byte but a letter, a digit and _ is escaped, so names differ when the
// parts do (case, dots, the escape itself), and every name is valid.
func TestName(t *testing.T) {
	seen := make(map[string][]string)
	for _, parts := range [][]string{
		{"shop", "orders", "setting.kafka_topic_list"},
		{"shop", "Orders", "setting.kafka_topic_list"},
		{"shop", "orders.x", "a"},
		{"shop", "orders", "x.a"},
		{"shop", "orders-2E", "a"},
		{"shop", "orders.", "a"},
		{"shop", "-", "a"},
		{"shop", "заказы", "a"},
		{"shop", "1t", "engine.0"},
	} {
		name := Name(parts...)
		if !ValidName(name) {
			t.Errorf("%q: %q is not valid", parts, name)
		}
		if other, ok := seen[name]; ok {
			t.Errorf("%q and %q both give %q", parts, other, name)
		}
		seen[name] = parts
	}
	if got := Name("shop", "orders", "setting.kafka_topic_list"); got != "shop.orders.setting-2Ekafka_topic_list" {
		t.Errorf("got %q", got)
	}
}

func TestParts(t *testing.T) {
	want := []string{"my-shop", "cluster", "c.1", "Été"}
	if got := Parts(Name(want...)); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
