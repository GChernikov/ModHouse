package modhouse

import (
	"context"
	"fmt"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/state"
)

// VerifyReport is the result of Verify.
type VerifyReport struct {
	Modules []ModuleVerification `json:"modules"`
}

// OK reports whether every object is present where expected.
func (r *VerifyReport) OK() bool {
	for _, m := range r.Modules {
		if len(m.Missing) > 0 || len(m.Misplaced) > 0 {
			return false
		}
	}

	return true
}

// ModuleVerification lists the schema objects of a module by outcome.
type ModuleVerification struct {
	Name      string         `json:"name"`
	Present   []string       `json:"present"`
	Missing   []string       `json:"missing,omitempty"`
	Misplaced []Misplacement `json:"misplaced,omitempty"`
}

// Misplacement is an object that exists on a wrong number of replicas.
type Misplacement struct {
	Object string `json:"object"`
	// Expected is where the object should exist: all replicas or exactly one.
	Expected Replicas `json:"expected"`
	// Hosts is the number of replicas that have the object, of Replicas in Shards.
	Hosts    int `json:"hosts"`
	Replicas int `json:"replicas"`
	Shards   int `json:"shards"`
}

// String tells where the object is and where it should be.
func (m Misplacement) String() string {
	want := string(m.Expected)
	if m.Expected == ReplicasOne && m.Shards > 1 {
		want = fmt.Sprintf("one per shard, %d shards", m.Shards)
	}

	return fmt.Sprintf("on %d of %d replicas, expected %s", m.Hosts, m.Replicas, want)
}

// Verify checks that every object of schema/ of the selected modules (not skipped by
// tag) exists; in cluster topology on every replica, or on exactly one replica of
// every shard for objects with replicas: one (docs/spec/TESTS_FORMAT.md, "verify"). Differences are
// in the report, not an error. No modhouse state is read.
func (e *Engine) Verify(ctx context.Context, opts ...RunOption) (*VerifyReport, error) {
	r, err := e.begin(ctx, opts, unvalidated)
	if err != nil {
		return nil, err
	}

	return r.verify(ctx)
}

func (r *run) verify(ctx context.Context) (*VerifyReport, error) {
	p, err := r.placement(ctx)
	if err != nil {
		return nil, err
	}

	rep := &VerifyReport{}
	for _, name := range r.order {
		mv := ModuleVerification{Name: name, Present: []string{}}
		for _, o := range r.moduleObjects(r.p.Module(name)) {
			n := p.Hosts[o.name]
			switch {
			case n == 0:
				mv.Missing = append(mv.Missing, o.name)
			case !placed(p, o.name, o.effect.Replicas):
				mv.Misplaced = append(mv.Misplaced, Misplacement{
					Object: o.name, Expected: expectedReplicas(o.effect.Replicas), Hosts: n, Replicas: p.Replicas,
					Shards: p.Shards,
				})
			default:
				mv.Present = append(mv.Present, o.name)
			}
		}
		rep.Modules = append(rep.Modules, mv)
	}

	return rep, nil
}

// placed reports whether an object is where its policy wants it: on every replica, or
// on exactly one replica of every shard (replicas: one).
func placed(p *ddl.Placement, name string, replicas Replicas) bool {
	if replicas != ReplicasOne {
		return p.Hosts[name] == p.Replicas
	}
	per := p.PerShard[name]
	if len(per) != p.Shards {
		return false
	}
	for _, n := range per {
		if n != 1 {
			return false
		}
	}

	return true
}

// placement returns where the objects of the run exist (in single topology: one
// replica of one shard).
func (r *run) placement(ctx context.Context) (*ddl.Placement, error) {
	if r.e.opts.topology.IsCluster() {
		return ddl.ReplicaPlacement(ctx, r.e.db, r.srv.Cluster, r.srv.Database)
	}
	var all []string
	for _, name := range r.order {
		all = append(all, r.objectNames(r.p.Module(name))...)
	}
	found, err := state.ExistingTables(ctx, r.e.db, all)
	if err != nil {
		return nil, err
	}
	p := &ddl.Placement{Replicas: 1, Shards: 1, Hosts: make(map[string]int), PerShard: make(map[string]map[int]int)}
	for n, ok := range found {
		if ok {
			p.Hosts[n], p.PerShard[n] = 1, map[int]int{1: 1}
		}
	}

	return p, nil
}

func expectedReplicas(r Replicas) Replicas {
	if r == ReplicasOne {
		return ReplicasOne
	}

	return ReplicasAll
}

// autoVerify runs Verify after Install / Adopt unless NoVerify or DryRun.
func (r *run) autoVerify(ctx context.Context) error {
	if r.ro.noVerify || r.ro.dryRun {
		return nil
	}
	rep, err := r.verify(ctx)
	if err != nil {
		return err
	}
	if !rep.OK() {
		return &VerifyError{Report: rep}
	}

	return nil
}
