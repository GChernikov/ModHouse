//go:build integration

package testenv_test

import (
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/testenv"
)

func TestScratch(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	admin := chtest.Open(t, env)
	e := &testenv.Env{Admin: admin, Open: chtest.Opener(env)}
	if env.IsCluster() {
		e.Cluster = env.Cluster
	}
	s, err := e.Create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var current string
	if err := s.DB.QueryRowContext(t.Context(), "SELECT currentDatabase()").Scan(&current); err != nil ||
		current != s.Name {
		t.Fatalf("connected to %q (%v), want %q", current, err, s.Name)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var n uint64
	if err := admin.QueryRowContext(t.Context(), "SELECT count() FROM clusterAllReplicas(?, system.databases) "+
		"WHERE name = ?", env.Cluster, s.Name).Scan(&n); err != nil && env.IsCluster() {
		t.Fatal(err)
	}
	if !env.IsCluster() {
		if err := admin.QueryRowContext(t.Context(), "SELECT count() FROM system.databases WHERE name = ?",
			s.Name).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if n != 0 {
		t.Fatalf("scratch database %s still exists on %d host(s)", s.Name, n)
	}
}
