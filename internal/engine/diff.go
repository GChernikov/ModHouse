package engine

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
)

// DiffReport is the result of Diff.
type DiffReport struct {
	Matching   int       `json:"matching"`
	OnlySource []string  `json:"only_source"`
	OnlyTarget []string  `json:"only_target"`
	Different  []DDLDiff `json:"different"`
	// Fires are the views of both databases that inserts into different tables fire.
	Fires []FiresDiff `json:"fires"`
	// HiddenViewArgs are the matching objects that call parameterised views whose
	// arguments either server hides (26.11+): their values are not compared, as a hidden
	// password.
	HiddenViewArgs []string `json:"hidden_view_args"`
}

// OK reports whether the databases have the same objects with the same DDL.
func (r *DiffReport) OK() bool {
	return len(r.OnlySource) == 0 && len(r.OnlyTarget) == 0 && len(r.Different) == 0 && len(r.Fires) == 0
}

// FiresDiff is a view of both databases that inserts into different tables fire
// (system.tables.dependencies_table): the DDL can be the same.
type FiresDiff struct {
	View   string   `json:"view"`
	Source []string `json:"source"`
	Target []string `json:"target"`
}

// DDLDiff is an object whose canonical DDL differs.
type DDLDiff struct {
	Object string `json:"object"`
	Source string `json:"source"`
	Target string `json:"target"`
	// Diff are the lines of Source and Target (ddl.LineDiff): "- " source, "+ " target.
	Diff string `json:"diff"`
}

// compareDDL returns the diff of two canonical DDLs of object, nil when the server
// reads them as the same statement (Canonicalizer.Same).
func compareDDL(ctx context.Context, k *ddl.Canonicalizer, object, source, target string) (*DDLDiff, error) {
	same, err := k.Same(ctx, source, target)
	if err != nil || same {
		return nil, err //nolint:wrapcheck // the caller names the object
	}

	return &DDLDiff{Object: object, Source: source, Target: target, Diff: k.LineDiff(ctx, source, target)}, nil
}

// Diff compares the canonical DDL (docs/spec/TESTS_FORMAT.md) of all objects of the
// current databases of source and target, both formatted by the source server, and the
// tables each view of both fires on; the state tables and .inner tables are excluded
// (docs/spec/CLI.md, "diff").
func Diff(ctx context.Context, source, target *sql.DB) (*DiffReport, error) {
	tables := DefaultStateTables()
	src, srcParams, err := canonicalDDL(ctx, source, source, tables)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	tgt, tgtParams, err := canonicalDDL(ctx, target, source, tables)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	// Same and LineDiff need only the formatting server: the DDL is canonical already;
	// the parameterised views of both databases tell which arguments either hides.
	maps.Copy(srcParams, tgtParams)
	k := &ddl.Canonicalizer{Conn: source, Parameterized: srcParams}
	rep := &DiffReport{
		OnlySource: []string{}, OnlyTarget: []string{}, Different: []DDLDiff{}, Fires: []FiresDiff{},
		HiddenViewArgs: []string{},
	}
	names := slices.Sorted(maps.Keys(src))
	for _, n := range names {
		t, ok := tgt[n]
		if !ok {
			rep.OnlySource = append(rep.OnlySource, n)

			continue
		}
		d, err := compareDDL(ctx, k, n, src[n], t)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if d != nil {
			rep.Different = append(rep.Different, *d)

			continue
		}
		rep.Matching++
		if k.HidesViewArgs(src[n], t) {
			rep.HiddenViewArgs = append(rep.HiddenViewArgs, n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(tgt)) {
		if _, ok := src[n]; !ok {
			rep.OnlyTarget = append(rep.OnlyTarget, n)
		}
	}
	srcFires, err := ddl.FiresOn(ctx, source)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	tgtFires, err := ddl.FiresOn(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	rep.Fires = diffFires(srcFires, tgtFires, func(v string) bool {
		_, a := src[v]
		_, b := tgt[v]

		return a && b
	})

	return rep, nil
}

// HiddenViewArgsText is the warning about the objects whose arguments of parameterised
// views were not compared (DiffReport.HiddenViewArgs).
func HiddenViewArgsText(objects []string) string {
	return "the server hides the arguments of the parameterised views these objects call (26.11+): their values " +
		"are not compared: " + strings.Join(objects, ", ")
}

// diffFires compares the tables each view fires on, for the views both databases have.
func diffFires(src, tgt map[string][]string, both func(string) bool) []FiresDiff {
	views := maps.Clone(src)
	maps.Insert(views, maps.All(tgt))
	out := []FiresDiff{}
	for _, v := range slices.Sorted(maps.Keys(views)) {
		a, b := slices.Sorted(slices.Values(src[v])), slices.Sorted(slices.Values(tgt[v]))
		if both(v) && !slices.Equal(a, b) {
			out = append(out, FiresDiff{View: v, Source: nonNil(a), Target: nonNil(b)})
		}
	}

	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}

	return s
}

// canonicalDDL returns the canonical DDL of the objects of the current database of db,
// formatted by the server of formatter, and its parameterised views.
func canonicalDDL(ctx context.Context, db, formatter *sql.DB, st StateTables,
) (map[string]string, map[string]bool, error) {
	k, err := ddl.NewCanonicalizer(ctx, db, formatter)
	if err != nil {
		return nil, nil, err
	}
	tables, err := ddl.Tables(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	out := make(map[string]string, len(tables))
	for _, t := range tables {
		if st.Has(t.Name) {
			continue
		}
		raw, err := ddl.ShowCreate(ctx, db, t.Name)
		if err != nil {
			return nil, nil, err
		}
		if out[t.Name], err = k.Canonical(ctx, raw); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", t.Name, err)
		}
	}

	return out, k.Parameterized, nil
}
