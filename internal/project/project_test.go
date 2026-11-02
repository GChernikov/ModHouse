package project

import "testing"

func TestDefaultPhases(t *testing.T) {
	ph := DefaultPhases()
	if len(ph) != 9 || !ph[4].Exempts("on_cluster") || ph[4].Replicas != ReplicasOne || !ph[5].HasTag("external") {
		t.Fatalf("%+v", ph)
	}
}
