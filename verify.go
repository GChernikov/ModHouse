package modhouse

import (
	"context"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/sqlfile"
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

// Verify checks that every object of schema/ of the selected modules (phases not
// skipped by tag) exists; in cluster topology on every replica, or on exactly one for
// phases with replicas: one (docs/spec/TESTS_FORMAT.md, "verify"). Differences are
// in the report, not an error. No modhouse state is read.
func (e *Engine) Verify(ctx context.Context, opts ...RunOption) (*VerifyReport, error) {
	r, err := e.begin(opts, false)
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
		for _, o := range r.schemaObjects(r.p.Module(name)) {
			n := hosts[o.name]
			want := replicas
			if o.replicas == ReplicasOne {
				want = 1
			}
			switch {
			case n == 0:
				mv.Missing = append(mv.Missing, o.name)
			case n != want:
				mv.Misplaced = append(mv.Misplaced, Misplacement{
					Object: o.name, Expected: expectedReplicas(o.replicas), Hosts: n, Replicas: replicas,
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
		db, err := ddl.CurrentDatabase(ctx, r.e.db)
		if err != nil {
			return nil, 0, err
		}
		p, err := ddl.ReplicaPlacement(ctx, r.e.db, t.Cluster, db)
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

// schemaObject is an object created by a schema file.
type schemaObject struct {
	name     string
	phase    string
	file     string
	replicas Replicas
}

// schemaObjects returns the objects created by the schema files of a module in phases
// not skipped by tag, in file order.
func (r *run) schemaObjects(m *Module) []schemaObject {
	var out []schemaObject
	for _, d := range m.Phases {
		if !d.Valid || r.skipped(d.Phase) {
			continue
		}
		ph, _ := r.phase(d.Phase)
		for _, f := range d.Files {
			for _, s := range sqlfile.Statements(string(f.Content)) {
				c, ok := sqlfile.ParseCreate(s)
				if !ok || slices.ContainsFunc(out, func(o schemaObject) bool { return o.name == c.Name }) {
					continue
				}
				out = append(out, schemaObject{name: c.Name, phase: d.Phase, file: f.Path, replicas: ph.Replicas})
			}
		}
	}

	return out
}

// phase returns the definition of a phase.
func (r *run) phase(name string) (Phase, bool) {
	for _, p := range r.e.opts.phases {
		if p.Name == name {
			return p, true
		}
	}

	return Phase{}, false
}
