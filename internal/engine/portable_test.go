package engine

import (
	"slices"
	"testing"

	"github.com/gchernikov/modhouse/internal/ddl"
)

// TestPortableNames: the variable of a place is the object and its role, upper-cased,
// [A-Z][A-Z0-9_]*; two places of one name get a suffix, in the order they come.
func TestPortableNames(t *testing.T) {
	p := &PortableDump{used: map[string]bool{}}
	got := []string{
		p.name("kafka_orders", "KAFKA_BROKER_LIST"), p.name("dict.customers", "SOURCE_PASSWORD"),
		p.name("dict_customers", "SOURCE_PASSWORD"), p.name("1st", "URL"), p.name("Événements", "HOST"),
	}
	want := []string{
		"KAFKA_ORDERS_KAFKA_BROKER_LIST", "DICT_CUSTOMERS_SOURCE_PASSWORD", "DICT_CUSTOMERS_SOURCE_PASSWORD_2",
		"V_1ST_URL", "V__V_NEMENTS_HOST",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestGroupedAllocator(t *testing.T) {
	a := groupedAllocator{names: &PortableDump{used: map[string]bool{"KAFKA_GROUP": true}}}
	place := ddl.PortablePlace{Address: "setting.kafka_group_name", Role: "GROUP", Value: "reporting"}
	first := a.allocate("KAFKA", "orders", place)
	second := a.allocate("KAFKA", "payments", place)
	if first.Name != "KAFKA_GROUP_2" || second.Name != first.Name || second.Object != "payments" {
		t.Fatalf("equal visible values did not share a collision-safe name: %+v %+v", first, second)
	}
	place.Value = "billing"
	if v := a.allocate("KAFKA", "billing", place); v.Name == first.Name {
		t.Fatal("distinct values were merged")
	}
	place.Value = "reporting"
	if v := a.allocate("OTHER", "orders", place); v.Name == first.Name {
		t.Fatal("unrelated resource scopes were merged")
	}
	place.Role = "TOPIC"
	if v := a.allocate("KAFKA", "orders", place); v.Name == first.Name {
		t.Fatal("distinct semantic roles were merged")
	}
	place.Required, place.Value = true, ""
	one := a.allocate("KAFKA", "orders", place)
	two := a.allocate("KAFKA", "payments", place)
	if !one.Required || !two.Required || one.Name == two.Name {
		t.Fatal("unknown secrets were merged")
	}
}
