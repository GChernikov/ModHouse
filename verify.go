package modhouse

import (
	"context"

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
	// Hosts is the number of replicas that have the object, of Replicas.
	Hosts    int `json:"hosts"`
	Replicas int `json:"replicas"`
}

// Verify checks that every object of schema/ of the selected modules (not skipped by
// tag) exists; in cluster topology on every replica, or on exactly one for objects
// with replicas: one (docs/spec/TESTS_FORMAT.md, "verify"). Differences are
// in the report, not an error. No modhouse state is read.
func (e *Engine) Verify(ctx context.Context, opts ...RunOption) (*VerifyReport, error) {
	r, err := e.begin(ctx, opts, false)
	if err != nil {
		return nil, err
	}

	return r.verify(ctx)
}

func (r *run) verify(ctx context.Context) (*VerifyReport, error) {
	hosts, replicas, err := r.placement(ctx)
	if err != nil {
		return nil, err
	}

	rep := &VerifyReport{}
	for _, name := range r.order {
		mv := ModuleVerification{Name: name, Present: []string{}}
		for _, o := range r.moduleObjects(r.p.Module(name)) {
			n := hosts[o.name]
			want := replicas
			if o.effect.Replicas == ReplicasOne {
				want = 1
			}
			switch {
			case n == 0:
				mv.Missing = append(mv.Missing, o.name)
			case n != want:
				mv.Misplaced = append(mv.Misplaced, Misplacement{
					Object: o.name, Expected: expectedReplicas(o.effect.Replicas), Hosts: n, Replicas: replicas,
				})
			default:
				mv.Present = append(mv.Present, o.name)
			}
		}
		rep.Modules = append(rep.Modules, mv)
	}

	return rep, nil
}

// placement returns, per object, the number of replicas that have it, and the number
// of replicas (1 in single topology).
func (r *run) placement(ctx context.Context) (map[string]int, int, error) {
	t := r.e.opts.topology
	if t.IsCluster() {
		p, err := ddl.ReplicaPlacement(ctx, r.e.db, r.srv.Cluster, r.srv.Database)
		if err != nil {
			return nil, 0, err
		}

		return p.Hosts, p.Replicas, nil
	}
	var all []string
	for _, name := range r.order {
		all = append(all, r.objectNames(r.p.Module(name))...)
	}
	found, err := state.ExistingTables(ctx, r.e.db, all)
	if err != nil {
		return nil, 0, err
	}
	hosts := make(map[string]int, len(found))
	for n, ok := range found {
		if ok {
			hosts[n] = 1
		}
	}

	return hosts, 1, nil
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
