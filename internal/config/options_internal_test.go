package config

import (
	"testing"

	"github.com/gchernikov/modhouse/internal/engine"
)

// The mode of the topology sets the cluster (cluster and replicated mode) and Replicated.
func TestTopologyOfMode(t *testing.T) {
	for mode, want := range map[string]engine.Topology{
		ModeSingle:     {},
		ModeCluster:    {Cluster: "c"},
		ModeReplicated: {Cluster: "c", Replicated: true},
	} {
		c := &Config{Topology: Topology{Mode: mode, Cluster: "c"}}
		got := c.topology()
		if got.Cluster != want.Cluster || got.Replicated != want.Replicated {
			t.Errorf("%s: cluster %q, replicated %v; want %q, %v", mode, got.Cluster, got.Replicated,
				want.Cluster, want.Replicated)
		}
	}
}
