package modhouse

import (
	"testing"

	"github.com/gchernikov/modhouse/internal/ddl"
)

// replicas: one is one replica of every shard; all is every replica.
func TestPlaced(t *testing.T) {
	p := &ddl.Placement{Replicas: 4, Shards: 2, Hosts: map[string]int{}, PerShard: map[string]map[int]int{
		"per_shard": {1: 1, 2: 1}, "one_shard": {1: 1}, "two_in_a_shard": {1: 2, 2: 1}, "all": {1: 2, 2: 2},
	}}
	for n, per := range p.PerShard {
		for _, c := range per {
			p.Hosts[n] += c
		}
	}
	for name, want := range map[string]bool{"per_shard": true, "one_shard": false, "two_in_a_shard": false, "all": false} {
		if got := placed(p, name, ReplicasOne); got != want {
			t.Errorf("one: %s %v, want %v", name, got, want)
		}
	}
	if !placed(p, "all", ReplicasAll) || placed(p, "per_shard", ReplicasAll) {
		t.Error("all")
	}
	m := Misplacement{Object: "r", Expected: ReplicasOne, Hosts: 4, Replicas: 4, Shards: 2}
	if got := m.String(); got != "on 4 of 4 replicas, expected one per shard, 2 shards" {
		t.Error(got)
	}
}
