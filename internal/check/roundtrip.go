package check

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// ruleRoundtrip is the rule of the Up → Down → Up of the new migrations.
const ruleRoundtrip = "down_roundtrip"

// roundtripFrom returns, for every installed module of the base whose migrations added
// since the base all have Down, the oldest of them: rolling back from it, that one
// included, returns the module to the base (engine.DownUp). A module with a new
// migration without Down, or new in HEAD (it is installed from its schema files, its
// migrations do not run), is left out: Down is not required.
func roundtripFrom(head *engine.Engine, base fs.FS, opts []engine.Option, installed []string,
) (map[string]int64, error) {
	hp, err := head.Load()
	if err != nil {
		return nil, err
	}
	baseEng, err := engine.New(nil, base, opts...)
	if err != nil {
		return nil, err
	}
	bp, err := baseEng.Load()
	if errors.Is(err, engine.ErrNoModules) {
		return nil, nil //nolint:nilnil // no module at the base
	}
	if err != nil {
		return nil, fmt.Errorf("base: %w", err)
	}
	out := make(map[string]int64)
	for _, name := range installed {
		bm, hm := bp.Module(name), hp.Module(name)
		if bm == nil || hm == nil {
			continue
		}
		old := make(map[int64]bool)
		for _, mig := range bm.Migrations {
			old[mig.Version] = true
		}
		var from int64
		all := true
		for _, mig := range hm.Migrations {
			if !mig.Valid || old[mig.Version] {
				continue
			}
			all = all && sqlfile.HasDown(string(mig.Content))
			if from == 0 || mig.Version < from {
				from = mig.Version
			}
		}
		if from > 0 && all {
			out[name] = from
		}
	}

	return out, nil
}

// roundtrip is the input of Consistency.roundtrip: the upgraded and the fresh database
// of compare, and the module of an object.
type roundtrip struct {
	from     map[string]int64
	upgrade  *sql.DB
	fresh    *sql.DB
	eng      *engine.Engine // on upgrade
	opts     []engine.RunOption
	owner    func(object string) string
	findings func(module string, problem string)
}

// roundtrip runs the Down sections of the new migrations in the upgraded database and
// compares it with the base schema installed into a third database, then runs them
// again and compares it with the fresh install (rule down_roundtrip). Only the objects
// of the modules rolled back are compared; a Down or Up that fails is a finding.
func (c *Consistency) roundtrip(ctx context.Context, rt roundtrip, drops *[]func() error) error {
	db, drop, err := c.NewDatabase(ctx)
	if err != nil {
		return err
	}
	*drops = append(*drops, drop)
	baseEng, err := engine.New(db, c.Base, c.Options...)
	if err != nil {
		return err
	}
	modules := slices.Sorted(maps.Keys(rt.from))
	if err := baseEng.InstallScratch(ctx, engine.Modules(modules...), engine.SkipTags(c.SkipTags...)); err != nil {
		return fmt.Errorf("install of the base: %w", err)
	}
	tables := rt.eng.StateTables()
	compare := func(target *sql.DB, after, ref string) error {
		diff, err := engine.Diff(ctx, rt.upgrade, target, tables)
		if err != nil {
			return err
		}
		for _, p := range roundtripProblems(diff, after, ref) {
			if m := rt.owner(p.object); rt.from[m] != 0 {
				rt.findings(m, p.text)
			}
		}

		return nil
	}
	err = rt.eng.DownUp(ctx, rt.from, func(ctx context.Context) error {
		return compare(db, "Down", "the schema of the base")
	}, rt.opts...)
	var failed *engine.RoundtripError
	switch {
	case errors.As(err, &failed):
		for _, m := range modules {
			if failed.Module == "" || failed.Module == m {
				rt.findings(m, failed.Error())
			}
		}

		return nil
	case err != nil:
		return err
	}

	return compare(rt.fresh, "Up again", "the fresh install")
}

type objectProblem struct {
	object, text string
}

// roundtripProblems describes the differences of the upgraded database after a step
// from a reference database.
func roundtripProblems(d *engine.DiffReport, after, ref string) []objectProblem {
	out := make([]objectProblem, 0, len(d.OnlySource)+len(d.OnlyTarget)+len(d.Different)+len(d.Fires))
	for _, n := range d.OnlySource {
		out = append(out, objectProblem{n, fmt.Sprintf("after %s, object %s exists, but not in %s", after, n, ref)})
	}
	for _, n := range d.OnlyTarget {
		out = append(out, objectProblem{n, fmt.Sprintf("after %s, object %s is missing, but in %s", after, n, ref)})
	}
	for _, x := range d.Different {
		out = append(out, objectProblem{x.Object, fmt.Sprintf(
			"after %s, object %s differs from %s (- after %s, + %s)\n  %s",
			after, x.Object, ref, after, ref, strings.ReplaceAll(x.Diff, "\n", "\n  "))})
	}
	for _, f := range d.Fires {
		out = append(out, objectProblem{f.View, fmt.Sprintf("after %s, view %s fires on %s, in %s on %s",
			after, f.View, tableList(f.Source), ref, tableList(f.Target))})
	}

	return out
}
