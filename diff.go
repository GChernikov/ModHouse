package modhouse

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"

	"github.com/gchernikov/modhouse/internal/ddl"
)

// DiffReport is the result of Diff.
type DiffReport struct {
	Matching   int       `json:"matching"`
	OnlySource []string  `json:"only_source"`
	OnlyTarget []string  `json:"only_target"`
	Different  []DDLDiff `json:"different"`
}

// OK reports whether the databases have the same objects with the same DDL.
func (r *DiffReport) OK() bool {
	return len(r.OnlySource) == 0 && len(r.OnlyTarget) == 0 && len(r.Different) == 0
}

// DDLDiff is an object whose canonical DDL differs.
type DDLDiff struct {
	Object string `json:"object"`
	Source string `json:"source"`
	Target string `json:"target"`
	// Diff are the lines of Source and Target (ddl.LineDiff): "- " source, "+ " target.
	Diff string `json:"diff"`
}

// Diff compares the canonical DDL (docs/spec/TESTS_FORMAT.md) of all objects of the
// current databases of source and target, both formatted by the source server; state
// tables (tables, zero value: the defaults) and .inner tables are excluded
// (docs/spec/CLI.md, "diff").
func Diff(ctx context.Context, source, target *sql.DB, tables StateTables) (*DiffReport, error) {
	d := DefaultStateTables()
	tables = StateTables{
		Versions:    cmp.Or(tables.Versions, d.Versions),
		Repeatables: cmp.Or(tables.Repeatables, d.Repeatables),
		Lock:        cmp.Or(tables.Lock, d.Lock),
	}
	src, err := canonicalDDL(ctx, source, source, tables)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	k := &ddl.Canonicalizer{Conn: source}
	tgt, err := canonicalDDL(ctx, target, source, tables)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	rep := &DiffReport{OnlySource: []string{}, OnlyTarget: []string{}, Different: []DDLDiff{}}
	names := slices.Sorted(maps.Keys(src))
	for _, n := range names {
		t, ok := tgt[n]
		switch {
		case !ok:
			rep.OnlySource = append(rep.OnlySource, n)
		case t != src[n]:
			same, err := k.Same(ctx, src[n], t)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", n, err)
			}
			if same {
				rep.Matching++

				continue
			}
			rep.Different = append(rep.Different, DDLDiff{
				Object: n, Source: src[n], Target: t,
				Diff: k.LineDiff(ctx, src[n], t),
			})
		default:
			rep.Matching++
		}
	}
	for _, n := range slices.Sorted(maps.Keys(tgt)) {
		if _, ok := src[n]; !ok {
			rep.OnlyTarget = append(rep.OnlyTarget, n)
		}
	}

	return rep, nil
}

// canonicalDDL returns the canonical DDL of the objects of the current database of db,
// formatted by the server of formatter.
func canonicalDDL(ctx context.Context, db, formatter *sql.DB, st StateTables) (map[string]string, error) {
	k, err := ddl.NewCanonicalizer(ctx, db, formatter)
	if err != nil {
		return nil, err
	}
	tables, err := ddl.Tables(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(tables))
	for _, t := range tables {
		if t.Name == st.Versions || t.Name == st.Repeatables || t.Name == st.Lock {
			continue
		}
		raw, err := ddl.ShowCreate(ctx, db, t.Name)
		if err != nil {
			return nil, err
		}
		if out[t.Name], err = k.Canonical(ctx, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
	}

	return out, nil
}
