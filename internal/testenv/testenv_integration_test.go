//go:build integration

package testenv_test

import (
	"context"
	"slices"
	"strings"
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

// TestScratchLeftovers: a scratch database older than LeftoverAge by the time in its
// name, or with a name of an older release, is reported; one just created is not. A
// database is dropped also when the context it was created with is canceled (a run
// stopped by a signal).
func TestScratchLeftovers(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	admin := chtest.Open(t, env)
	e := &testenv.Env{Admin: admin, Open: chtest.Opener(env)}
	ctx, cancel := context.WithCancel(t.Context())
	s, err := e.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	_, random, _ := strings.Cut(strings.TrimPrefix(s.Name, testenv.Prefix), "_")
	// Of 2000, and of a release that named it modhouse_scratch_<random>.
	old := []string{testenv.Prefix + "20000101000000_" + random, testenv.Prefix + random}
	for _, name := range old {
		if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name) })
	}
	left, err := e.Leftovers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range old {
		if !slices.Contains(left, name) {
			t.Errorf("%s not reported: %v", name, left)
		}
	}
	if slices.Contains(left, s.Name) {
		t.Errorf("a new database reported: %v", left)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var n uint64
	if err := admin.QueryRowContext(t.Context(), "SELECT count() FROM system.databases WHERE name = ?", s.Name).
		Scan(&n); err != nil || n != 0 {
		t.Fatalf("%s after Close: %d %v", s.Name, n, err)
	}
}
