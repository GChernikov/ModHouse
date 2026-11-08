package modhousetest

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// DefaultParallel is the default number of modules checked at the same time.
const DefaultParallel = 4

// NewDatabase creates an empty scratch database and returns a connection to it and a
// function that drops it.
type NewDatabase = modhouse.NewDatabase

// Consistency checks schema(base) + migrations(head) == schema(head)
// (docs/spec/TESTS_FORMAT.md, "check consistency"): database A gets schema/ of base and
// then the migrations and repeatables of head, database B gets a fresh install of head;
// their objects are compared as canonical DDL, and the objects of B with schema.lock of
// their modules. By default one pair of databases holds the selected modules with their
// dependencies and every difference is reported for the module of the object; Isolated
// checks each selected module with only its dependencies in a pair of its own. It reads
// no modhouse state.
type Consistency struct {
	// Base and Head hold the modules at the base revision and now.
	Base, Head fs.FS
	// Options are the Engine options of the project (topology, vars, policies, dump).
	Options []modhouse.Option
	// Modules selects modules; empty = all modules of Head.
	Modules []string
	// SkipTags skips schema objects with these tags and what references them (objects
	// tagged external are included by default).
	SkipTags []string
	// NewDatabase creates the scratch databases (two, or two per module with Isolated).
	NewDatabase NewDatabase
	// Isolated checks every selected module in its own pair of databases with only its
	// dependencies, so that a module relying on objects of a module it does not depend
	// on fails; a difference in a dependency is reported for each module that installs
	// it. Slower: the dependencies are installed once per module.
	Isolated bool
	// Parallel is the number of modules checked at the same time with Isolated; zero
	// means DefaultParallel.
	Parallel int
}

// ConsistencyReport is the result of Consistency.
type ConsistencyReport struct {
	// Unchanged is true when Base and Head hold the same files: nothing was checked.
	Unchanged bool                `json:"unchanged,omitempty"`
	Modules   []ModuleConsistency `json:"modules"`
}

// OK reports whether every module is consistent.
func (r *ConsistencyReport) OK() bool {
	for _, m := range r.Modules {
		if !m.OK() {
			return false
		}
	}

	return true
}

// ModuleConsistency is the result of one module. Upgrade is database A (base +
// migrations), Fresh is database B.
type ModuleConsistency struct {
	Name string `json:"name"`
	// Diff compares Upgrade (source) with Fresh (target).
	Diff *modhouse.DiffReport `json:"diff"`
	// SchemaLock lists the problems of schema.lock against Fresh: objects not in
	// schema.lock or with another DDL hash, or a missing schema.lock.
	SchemaLock []string `json:"schema_lock,omitempty"`
}

// OK reports whether the module is consistent.
func (m *ModuleConsistency) OK() bool { return m.Diff.OK() && len(m.SchemaLock) == 0 }

// RunConsistency runs the check inside a Go test: every module becomes a subtest.
func RunConsistency(t *testing.T, c *Consistency) {
	t.Helper()
	rep, err := c.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Unchanged {
		t.Skip("no changes between base and head")
	}
	for _, m := range rep.Modules {
		t.Run(m.Name, func(t *testing.T) {
			for _, p := range m.Problems() {
				t.Error(p)
			}
		})
	}
}

// Problems describes every difference of the module, one per item.
func (m *ModuleConsistency) Problems() []string {
	out := make([]string, 0, len(m.Diff.OnlySource)+len(m.Diff.OnlyTarget)+len(m.Diff.Different)+len(m.SchemaLock))
	for _, n := range m.Diff.OnlySource {
		out = append(out, fmt.Sprintf("object %s: present after upgrade but missing in the fresh schema", n))
	}
	for _, n := range m.Diff.OnlyTarget {
		out = append(out, fmt.Sprintf("object %s: missing after upgrade but present in the fresh schema", n))
	}
	for _, d := range m.Diff.Different {
		p := fmt.Sprintf("object %s: DDL mismatch (- upgrade, + fresh)\n  %s", d.Object,
			strings.ReplaceAll(d.Diff, "\n", "\n  "))
		if nullableOnly(d.Source, d.Target) {
			p += "\n  " + nullableFact
		}
		out = append(out, p)
	}
	for _, p := range m.SchemaLock {
		out = append(out, "schema.lock: "+p)
	}

	return out
}

// nullableFact explains a difference of Nullable only (docs/research/SOURCE_INSIGHTS.md,
// A5).
const nullableFact = "the columns differ in Nullable only: with data_type_default_nullable in the profile, " +
	"CREATE makes a column without NULL / NOT NULL Nullable and ALTER ADD / MODIFY COLUMN does not before " +
	"ClickHouse 26.10 (before 26.6 NOT NULL under ON CLUSTER also became Nullable) — a fact of the server, not " +
	"of the migration: write Nullable(…) or the plain type with NOT NULL in both"

// nullableOnly reports whether two DDLs differ, and are equal once every Nullable(T)
// is T and NULL / NOT NULL after a type are dropped.
func nullableOnly(a, b string) bool {
	return a != b && slices.Equal(withoutNullable(a), withoutNullable(b))
}

func withoutNullable(ddl string) []string {
	var (
		out    []string
		closes []int // depths of the parentheses of Nullable(
		depth  int
	)
	toks := sqlfile.Lex(ddl)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.Kind == sqlfile.Comment:
		case t.Is("Nullable") && i+1 < len(toks) && toks[i+1].Is("("):
			depth++
			closes = append(closes, depth)
			i++
		case t.Is("("):
			depth++
			out = append(out, t.Text)
		case t.Is(")") && len(closes) > 0 && closes[len(closes)-1] == depth:
			closes = closes[:len(closes)-1]
			depth--
		case t.Is(")"):
			depth--
			out = append(out, t.Text)
		case strings.EqualFold(t.Text, "NOT") && i+1 < len(toks) && strings.EqualFold(toks[i+1].Text, "NULL"):
			i++
		case strings.EqualFold(t.Text, "NULL") && t.Kind == sqlfile.Word:
		default:
			out = append(out, t.Text)
		}
	}

	return out
}

// ErrNoScratch is returned by Check without NewDatabase.
var ErrNoScratch = errors.New("consistency needs scratch databases (NewDatabase)")

// Check runs the check. Differences are in the report; an error means a module could
// not be installed or compared.
func (c *Consistency) Check(ctx context.Context) (*ConsistencyReport, error) {
	same, err := sameFiles(c.Base, c.Head)
	if err != nil {
		return nil, err
	}
	if same {
		return &ConsistencyReport{Unchanged: true, Modules: []ModuleConsistency{}}, nil
	}
	if c.NewDatabase == nil {
		return nil, ErrNoScratch
	}
	eng, err := modhouse.New(nil, c.Head, c.Options...)
	if err != nil {
		return nil, err
	}
	modules := c.Modules
	if len(modules) == 0 {
		inv, err := eng.Inventory()
		if err != nil {
			return nil, err
		}
		for _, m := range inv.Modules {
			modules = append(modules, m.Name)
		}
	} else if _, err := eng.Inventory(modhouse.Modules(modules...)); err != nil {
		return nil, err
	}

	if !c.Isolated {
		var drops []func() error
		results, err := c.compare(ctx, modules, "", &drops)
		err = errors.Join(err, dropAll(drops))
		if err != nil {
			return nil, err
		}

		return &ConsistencyReport{Modules: results}, nil
	}
	parallel := c.Parallel
	if parallel <= 0 {
		parallel = DefaultParallel
	}
	results := make([]ModuleConsistency, len(modules))
	errs := make([]error, len(modules))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, m := range modules {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i], errs[i] = c.module(ctx, m)
			if errs[i] != nil {
				errs[i] = fmt.Errorf("module %s: %w", m, errs[i])
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	return &ConsistencyReport{Modules: results}, nil
}

// module checks one module (Isolated); the scratch databases are dropped also after an
// error.
func (c *Consistency) module(ctx context.Context, module string) (ModuleConsistency, error) {
	var drops []func() error
	res, err := c.compare(ctx, []string{module}, module, &drops)
	err = errors.Join(err, dropAll(drops))
	if err != nil {
		return ModuleConsistency{}, err
	}

	return res[0], nil
}

// compare installs the modules (with their dependencies) into a pair of databases and
// compares them. Differences go to the module of the object, or all to into when set
// (Isolated); the result has one entry per installed module, or the one of into.
func (c *Consistency) compare(ctx context.Context, modules []string, into string,
	drops *[]func() error,
) ([]ModuleConsistency, error) {
	opts := []modhouse.RunOption{modhouse.Modules(modules...)}
	if len(c.SkipTags) > 0 {
		opts = append(opts, modhouse.SkipTags(c.SkipTags...))
	}
	head, err := modhouse.New(nil, c.Head, c.Options...)
	if err != nil {
		return nil, err
	}
	inv, err := head.Inventory(opts...)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	// install creates a scratch database and installs base (nil: none), then Head,
	// recording which module created each object.
	install := func(base fs.FS, owners map[string]string) (*sql.DB, *modhouse.Engine, error) {
		db, drop, err := c.NewDatabase(ctx)
		if err != nil {
			return nil, nil, err
		}
		mu.Lock()
		*drops = append(*drops, drop)
		mu.Unlock()
		eng, err := modhouse.New(db, c.Head, c.Options...)
		if err != nil {
			return nil, nil, err
		}

		err = eng.InstallScratch(ctx, base, append(slices.Clone(opts), modhouse.Owners(owners))...)

		return db, eng, err
	}
	upgradeOwners, freshOwners := make(map[string]string), make(map[string]string)
	var (
		upgrade, fresh       *sql.DB
		eng, freshEng        *modhouse.Engine
		upgradeErr, freshErr error
		wg                   sync.WaitGroup
	)
	wg.Go(func() { upgrade, eng, upgradeErr = install(c.Base, upgradeOwners) })
	wg.Go(func() { fresh, freshEng, freshErr = install(nil, freshOwners) })
	wg.Wait()
	if upgradeErr != nil {
		return nil, fmt.Errorf("upgrade path: %w", upgradeErr)
	}
	if freshErr != nil {
		return nil, fmt.Errorf("fresh install: %w", freshErr)
	}
	diff, err := modhouse.Diff(ctx, upgrade, fresh, eng.StateTables())
	if err != nil {
		return nil, err
	}

	rep := newReports(inv, into)
	owner := func(object string) *ModuleConsistency {
		return rep.of(cmp.Or(inv.Owners[object], freshOwners[object], upgradeOwners[object]))
	}
	rep.addDiff(diff, owner, freshOwners)
	if err := rep.addLock(freshEng.CheckSchemaLock(ctx, opts...)); err != nil {
		return nil, err
	}

	return rep.list, nil
}

// dropAll drops the scratch databases at the same time.
func dropAll(drops []func() error) error {
	errs := make([]error, len(drops))
	var wg sync.WaitGroup
	for i, drop := range drops {
		wg.Go(func() { errs[i] = drop() })
	}
	wg.Wait()

	return errors.Join(errs...)
}

// reports holds the results of compare, one per module.
type reports struct {
	list  []ModuleConsistency
	index map[string]int
	into  string
}

func newReports(inv *modhouse.Inventory, into string) *reports {
	r := &reports{index: make(map[string]int), into: into}
	names := []string{into}
	if into == "" {
		names = names[:0]
		for _, m := range inv.Modules {
			names = append(names, m.Name)
		}
	}
	for i, n := range names {
		r.index[n] = i
		r.list = append(r.list, ModuleConsistency{Name: n, Diff: &modhouse.DiffReport{
			OnlySource: []string{}, OnlyTarget: []string{}, Different: []modhouse.DDLDiff{},
		}})
	}

	return r
}

// of returns the result of a module: into when set; the first module for an object of
// no installed module (cannot happen: every object is created by one).
func (r *reports) of(module string) *ModuleConsistency {
	i, ok := r.index[module]
	if r.into != "" || !ok {
		i = 0
	}

	return &r.list[i]
}

// addDiff distributes the differences over the modules; every object of the fresh
// install that does not differ counts as matching.
func (r *reports) addDiff(diff *modhouse.DiffReport, owner func(string) *ModuleConsistency,
	fresh map[string]string,
) {
	differs := make(map[string]bool)
	for _, n := range diff.OnlySource {
		m := owner(n)
		m.Diff.OnlySource = append(m.Diff.OnlySource, n)
	}
	for _, n := range diff.OnlyTarget {
		m := owner(n)
		m.Diff.OnlyTarget = append(m.Diff.OnlyTarget, n)
		differs[n] = true
	}
	for _, d := range diff.Different {
		m := owner(d.Object)
		m.Diff.Different = append(m.Diff.Different, d)
		differs[d.Object] = true
	}
	for n := range fresh {
		if !differs[n] {
			owner(n).Diff.Matching++
		}
	}
}

// addLock adds the result of CheckSchemaLock; other errors are returned.
func (r *reports) addLock(err error) error {
	var lockErr *modhouse.SchemaLockError
	if !errors.As(err, &lockErr) {
		return err
	}
	for _, m := range lockErr.NoLock {
		res := r.of(m)
		res.SchemaLock = append(res.SchemaLock, "module "+m+" has no schema.lock (run modhouse schema refresh)")
	}
	diffs := make(map[string]string, len(lockErr.Diffs))
	for _, d := range lockErr.Diffs {
		diffs[d.Object] = "\n  (- schema.lock, + fresh)\n  " + strings.ReplaceAll(d.Diff, "\n", "\n  ")
	}
	for _, o := range lockErr.Mismatched {
		module, _, _ := strings.Cut(o, "/")
		res := r.of(module)
		res.SchemaLock = append(res.SchemaLock,
			o+": differs from a fresh install (run modhouse schema refresh)"+diffs[o])
	}

	return nil
}

// sameFiles reports whether two file trees hold the same files with the same content.
func sameFiles(a, b fs.FS) (bool, error) {
	fa, err := files(a)
	if err != nil {
		return false, err
	}
	fb, err := files(b)
	if err != nil {
		return false, err
	}
	if !slices.Equal(slices.Sorted(maps.Keys(fa)), slices.Sorted(maps.Keys(fb))) {
		return false, nil
	}
	for p, data := range fa {
		if !bytes.Equal(data, fb[p]) {
			return false, nil
		}
	}

	return true, nil
}

func files(fsys fs.FS) (map[string][]byte, error) {
	out := make(map[string][]byte)
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		out[p] = data

		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}

	return out, err
}
