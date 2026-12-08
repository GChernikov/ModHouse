package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/ClickHouse/clickhouse-go/v2"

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
	// Unverified are the matching objects whose DDL is equal only where one server shows
	// a value the other hides (ddl.HiddenOnly): those values are not compared.
	Unverified []string `json:"unverified"`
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

// DDLDiff is an object whose canonical DDL differs, as shown to a person: the queries of
// its URLs are tags (ddl.ShowURLs).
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

	return &DDLDiff{
		Object: object, Source: ddl.ShowURLs(source), Target: ddl.ShowURLs(target),
		Diff: k.LineDiff(ctx, source, target),
	}, nil
}

// compare records an object of both databases: matching (unverified when equal only
// through a value one hides), or different.
func (r *DiffReport) compare(ctx context.Context, k *ddl.Canonicalizer, name, source, target string) error {
	if source == target {
		r.Matching++

		return nil
	}
	d, err := compareDDL(ctx, k, name, source, target)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if d != nil {
		r.Different = append(r.Different, *d)

		return nil
	}
	r.Matching++
	if ddl.HiddenOnly(source, target) {
		r.Unverified = append(r.Unverified, name)
	}

	return nil
}

// Diff compares the canonical DDL (docs/spec/TESTS_FORMAT.md) of all objects of the
// current databases of source and target, both formatted by the source server, and the
// tables each view of both fires on; the state tables and .inner tables are excluded
// (docs/spec/CLI.md, "diff").
func Diff(ctx context.Context, source, target *sql.DB) (*DiffReport, error) {
	src, err := canonicalDDL(ctx, source, source, DefaultStateTables())
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}

	return diffFrom(ctx, source, target, src)
}

// diffFrom compares against an already collected canonical source schema. Refresh
// uses the same snapshot to prove both the generated files and the lock entries.
func diffFrom(ctx context.Context, source, target *sql.DB, src map[string]string) (*DiffReport, error) {
	// Same and LineDiff need only the formatting server: the DDL is canonical already.
	k := &ddl.Canonicalizer{Conn: source}
	tgt, err := canonicalDDL(ctx, target, source, DefaultStateTables())
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	rep := &DiffReport{
		OnlySource: []string{}, OnlyTarget: []string{}, Different: []DDLDiff{}, Fires: []FiresDiff{},
		Unverified: []string{},
	}
	names := slices.Sorted(maps.Keys(src))
	for _, n := range names {
		t, ok := tgt[n]
		switch {
		case !ok:
			rep.OnlySource = append(rep.OnlySource, n)
		default:
			if err := rep.compare(ctx, k, n, src[n], t); err != nil {
				return nil, err
			}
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
// formatted by the server of formatter.
func canonicalDDL(ctx context.Context, db, formatter *sql.DB, st StateTables) (map[string]string, error) {
	// A refreshable view may remove an internal replacement table between
	// listing the catalog and SHOW CREATE. Retry the whole catalog, not just
	// the missing object: never silently omit a table from the comparison.
read:
	for attempt := 0; ; attempt++ {
		k, err := ddl.NewCanonicalizer(ctx, db, formatter)
		if err != nil {
			return nil, err
		}

		out := make(map[string]string, len(k.Objects))
		for _, name := range slices.Sorted(maps.Keys(k.Objects)) {
			if st.Has(name) {
				continue
			}
			raw, err := ddl.ShowCreate(ctx, db, name)
			if err != nil {
				if attempt < 2 && vanishedReplacement(name, err) {
					continue read
				}
				return nil, err
			}
			if out[name], err = k.Canonical(ctx, raw); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}

		return out, nil
	}
}

// The name format comes from ClickHouse TemporaryReplaceTableName::fromString.
// 60 (UNKNOWN_TABLE) and 390 (CANNOT_GET_CREATE_TABLE_QUERY) are possible when
// the replacement table has disappeared. Other errors are not retried.
var replacementTableName = regexp.MustCompile(`^_tmp_replace_\w+_\w+package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/ClickHouse/clickhouse-go/v2"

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
	// Unverified are the matching objects whose DDL is equal only where one server shows
	// a value the other hides (ddl.HiddenOnly): those values are not compared.
	Unverified []string `json:"unverified"`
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

// DDLDiff is an object whose canonical DDL differs, as shown to a person: the queries of
// its URLs are tags (ddl.ShowURLs).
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

	return &DDLDiff{
		Object: object, Source: ddl.ShowURLs(source), Target: ddl.ShowURLs(target),
		Diff: k.LineDiff(ctx, source, target),
	}, nil
}

// compare records an object of both databases: matching (unverified when equal only
// through a value one hides), or different.
func (r *DiffReport) compare(ctx context.Context, k *ddl.Canonicalizer, name, source, target string) error {
	if source == target {
		r.Matching++

		return nil
	}
	d, err := compareDDL(ctx, k, name, source, target)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if d != nil {
		r.Different = append(r.Different, *d)

		return nil
	}
	r.Matching++
	if ddl.HiddenOnly(source, target) {
		r.Unverified = append(r.Unverified, name)
	}

	return nil
}

// Diff compares the canonical DDL (docs/spec/TESTS_FORMAT.md) of all objects of the
// current databases of source and target, both formatted by the source server, and the
// tables each view of both fires on; the state tables and .inner tables are excluded
// (docs/spec/CLI.md, "diff").
func Diff(ctx context.Context, source, target *sql.DB) (*DiffReport, error) {
	src, err := canonicalDDL(ctx, source, source, DefaultStateTables())
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}

	return diffFrom(ctx, source, target, src)
}

// diffFrom compares against an already collected canonical source schema. Refresh
// uses the same snapshot to prove both the generated files and the lock entries.
func diffFrom(ctx context.Context, source, target *sql.DB, src map[string]string) (*DiffReport, error) {
	// Same and LineDiff need only the formatting server: the DDL is canonical already.
	k := &ddl.Canonicalizer{Conn: source}
	tgt, err := canonicalDDL(ctx, target, source, DefaultStateTables())
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	rep := &DiffReport{
		OnlySource: []string{}, OnlyTarget: []string{}, Different: []DDLDiff{}, Fires: []FiresDiff{},
		Unverified: []string{},
	}
	names := slices.Sorted(maps.Keys(src))
	for _, n := range names {
		t, ok := tgt[n]
		switch {
		case !ok:
			rep.OnlySource = append(rep.OnlySource, n)
		default:
			if err := rep.compare(ctx, k, n, src[n], t); err != nil {
				return nil, err
			}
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
// formatted by the server of formatter.
func canonicalDDL(ctx context.Context, db, formatter *sql.DB, st StateTables) (map[string]string, error) {
)

func vanishedReplacement(name string, err error) bool {
	var ex *clickhouse.Exception
	return replacementTableName.MatchString(name) && errors.As(err, &ex) && (ex.Code == 60 || ex.Code == 390)
}
