package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/state"
)

// previous returns the names of the migrations the previous migrator applied
// (adopt.previous), nil without the query. Every name must be the alias of a migration
// of the project (any module, selected or not): a name without one is a migration of
// the previous migrator that modhouse does not have, and adopting would lose it.
func (r *run) previous(ctx context.Context) (map[string]bool, error) {
	q := r.e.opts.adopt.Previous
	if q == "" || r.prevRead {
		return r.prev, nil
	}
	names, err := chsql.Set(ctx, r.e.db, q)
	if err != nil {
		return nil, fmt.Errorf("adopt.previous: %w", err)
	}
	known := make(map[string]bool)
	for _, m := range r.p.Modules {
		for _, mig := range m.Migrations {
			for _, a := range mig.Aliases {
				known[a] = true
			}
		}
	}
	var unknown []string
	for n := range names {
		if !known[n] {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)

		return nil, &PreviousError{Unknown: unknown}
	}
	r.prev, r.prevRead = names, true

	return names, nil
}

// resumeAdopt plans a module of a managed database that is not installed as adopted
// (nil when it is to be bootstrapped): an adopt of it was interrupted (the journal has
// adopt events of it), or the database was adopted and the previous migrator applied
// migrations of the module (one not selected then, or adopted before the module had
// them). Bootstrapping such a module would record migrations it does not have as
// applied.
func (r *run) resumeAdopt(ctx context.Context, snap *snapshot, m *Module, ms *state.ModuleState,
) (*ModulePlan, error) {
	interrupted := false
	for _, e := range ms.Latest {
		interrupted = interrupted || e.Action == state.Adopt
	}
	if !interrupted && (r.e.opts.adopt.Previous == "" || !wasAdopted(snap.journal)) {
		return nil, nil //nolint:nilnil // bootstrap
	}
	prev, err := r.previous(ctx)
	if err != nil {
		return nil, err
	}
	if !interrupted {
		if !slices.ContainsFunc(m.Migrations, func(mig *Migration) bool { return appliedBy(prev, mig) != none }) {
			return nil, nil //nolint:nilnil // nothing of the module applied: bootstrap
		}
		if !r.e.opts.adopt.Auto {
			return nil, &PreviousError{Module: m.Name, Unadopted: true}
		}
	}
	mp, err := r.adoptModule(m, ms, prev)
	if err != nil {
		return nil, err
	}
	if !mp.checkAfter {
		if err := r.adoptable(ctx, []string{m.Name}); err != nil {
			return nil, err
		}
	}

	return mp, nil
}

// wasAdopted reports whether a module of the database was adopted.
func wasAdopted(j state.Journal) bool {
	return slices.ContainsFunc(j, func(e state.Event) bool { return e.Action == state.Adopt })
}

// coverage tells how much of a migration the previous migrator applied.
type coverage int

const (
	none   coverage = iota // no alias, or none of its aliases applied
	partly                 // some of the aliases of a squash, not all
	all                    // every alias
)

// appliedBy returns how much of a migration the names of the previous migrator cover.
func appliedBy(prev map[string]bool, mig *Migration) coverage {
	n := 0
	for _, a := range mig.Aliases {
		if prev[a] {
			n++
		}
	}
	switch {
	case n == 0:
		return none
	case n < len(mig.Aliases):
		return partly
	default:
		return all
	}
}

// adoptModule plans the migrations of a module that is adopted. Without the previous
// migrator (prev nil) every migration is recorded. With it, a migration is done when
// the previous migrator applied every one of its aliases (some of them only: an error,
// a squash cannot be executed in part) or the journal has it applied (an interrupted
// adopt); done ones are recorded with the adopt event, the
// others executed, and the done ones must come first in the order of the module: a
// done migration after one that is not is a gap the previous migrator left, which
// modhouse cannot replay in order. A module with migrations to execute is compared with
// schema.lock after them (checkAfter).
func (r *run) adoptModule(m *Module, ms *state.ModuleState, prev map[string]bool) (*ModulePlan, error) {
	mp := &ModulePlan{Name: m.Name, Action: ActionAdopt}
	var first *Migration // the first migration not done
	for _, mig := range m.Migrations {
		_, recorded := ms.Applied(mig.Version)
		by := appliedBy(prev, mig)
		done := prev == nil || recorded || by == all
		switch {
		case !recorded && by == partly:
			return nil, &PreviousError{Module: m.Name, Partly: mig.Path}
		case done && first != nil:
			return nil, &PreviousError{Module: m.Name, Gap: mig.Path, Before: first.Path}
		case recorded:
			continue // recorded by an interrupted adopt
		}
		step := StepRecord
		if !done {
			step = StepExecute
			first = mig
			mp.checkAfter = true
		}
		mpl, err := r.migrationPlan(mig, step)
		if err != nil {
			return nil, err
		}
		mp.Migrations = append(mp.Migrations, mpl)
	}

	return mp, nil
}
