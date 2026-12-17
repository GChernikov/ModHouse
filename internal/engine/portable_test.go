package engine

import (
	"slices"
	"testing"
)

// TestPortableNames: the variable of a place is the module, the object and the
// components of the address, each escaped (envsub.Name): the same whatever the other
// places, distinct for distinct places, and not taken when the schema files have it at
// another place.
func TestPortableNames(t *testing.T) {
	p := &PortableDump{module: "m", keeper: &keeper{}, reserved: map[string][]string{
		"m.t.setting.kafka_topic_list": {"t setting.kafka_topic_list"},
		"m.u.source.password":          {"v source.password"},
	}}
	got := make([]string, 0, 6)
	for _, c := range [][2]string{
		{"kafka_orders", "setting.kafka_broker_list"},
		{"dict.customers", "source.password"},
		{"dict_customers", "source.password"},
		{"Événements", "source.host"},
		{"t", "engine.1"},
		{"t", "setting.kafka_topic_list"},
	} {
		name, free := p.name(c[0], c[1])
		if !free {
			t.Errorf("%q is free", c)
		}
		got = append(got, name)
	}
	want := []string{
		"m.kafka_orders.setting.kafka_broker_list", "m.dict-2Ecustomers.source.password",
		"m.dict_customers.source.password", "m.-C3-89v-C3-A9nements.source.host", "m.t.engine.1",
		"m.t.setting.kafka_topic_list",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if _, free := p.name("u", "source.password"); free || len(p.keeper.conflicts) != 1 {
		t.Errorf("a variable the author wrote at another place is taken: %+v", p.keeper.conflicts)
	}
}
