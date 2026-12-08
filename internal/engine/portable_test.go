package engine

import (
	"slices"
	"testing"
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
