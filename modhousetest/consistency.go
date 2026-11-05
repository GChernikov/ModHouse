package modhousetest

import (
	"bytes"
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
)

// DefaultParallel is the default number of modules checked at the same time.
const DefaultParallel = 4

// NewDatabase creates an empty scratch database and returns a connection to it and a
// function that drops it.
type NewDatabase func(ctx context.Context) (*sql.DB, func() error, error)

// Consistency checks schema(base) + migrations(head) == schema(head) per module
// (docs/spec/TESTS_FORMAT.md, "check consistency"): for each selected module, database
// A gets schema/ of base and then the migrations and repeatables of head, database B
// gets a fresh install of head; their objects are compared after normalisation, and
// the objects of B with schema.lock of the module. It reads no modhouse state.
type Consistency struct {
	// Base and Head hold the modules at the base revision and now.
	Base, Head fs.FS
	// Options are the Engine options of the project (topology, vars, phases, dump).
	Options []modhouse.Option
	// Modules selects modules; empty = all modules of Head.
	Modules []string
	// SkipTags skips schema phases with these tags (external phases are included by
	// default).
	SkipTags []string
	// NewDatabase creates the scratch databases (two per module).
	NewDatabase NewDatabase
	// Parallel is the number of modules checked at the same time; zero means
	// DefaultParallel.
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
		out = append(out, fmt.Sprintf("object %s: DDL mismatch (- upgrade, + fresh)\n  %s", d.Object,
			strings.ReplaceAll(d.Diff, "\n", "\n  ")))
	}
	for _, p := range m.SchemaLock {
		out = append(out, "schema.lock: "+p)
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

// module checks one module; the scratch databases are dropped also after an error.
func (c *Consistency) module(ctx context.Context, module string) (ModuleConsistency, error) {
	var drops []func() error
	res, err := c.compare(ctx, module, &drops)
	for _, drop := range drops {
		err = errors.Join(err, drop())
	}

	return res, err
}

func (c *Consistency) compare(ctx context.Context, module string, drops *[]func() error) (ModuleConsistency, error) {
	res := ModuleConsistency{Name: module}
	opts := []modhouse.RunOption{modhouse.Modules(module)}
	if len(c.SkipTags) > 0 {
		opts = append(opts, modhouse.SkipTags(c.SkipTags...))
	}
	// install creates a scratch database and installs base (nil: none), then Head.
	install := func(base fs.FS) (*sql.DB, *modhouse.Engine, error) {
		db, drop, err := c.NewDatabase(ctx)
		if err != nil {
			return nil, nil, err
		}
		*drops = append(*drops, drop)
		eng, err := modhouse.New(db, c.Head, c.Options...)
		if err != nil {
			return nil, nil, err
		}
		err = eng.InstallScratch(ctx, base, opts...)

		return db, eng, err
	}
	upgrade, eng, err := install(c.Base)
	if err != nil {
		return res, fmt.Errorf("upgrade path: %w", err)
	}
	fresh, freshEng, err := install(nil)
	if err != nil {
		return res, fmt.Errorf("fresh install: %w", err)
	}
	if res.Diff, err = modhouse.Diff(ctx, upgrade, fresh, eng.StateTables()); err != nil {
		return res, err
	}
	var lockErr *modhouse.SchemaLockError
	switch err := freshEng.CheckSchemaLock(ctx, opts...); {
	case errors.As(err, &lockErr):
		for _, m := range lockErr.NoLock {
			res.SchemaLock = append(res.SchemaLock, "module "+m+" has no schema.lock (run modhouse schema refresh)")
		}
		diffs := make(map[string]string, len(lockErr.Diffs))
		for _, d := range lockErr.Diffs {
			diffs[d.Object] = "\n  (- schema.lock, + fresh)\n  " + strings.ReplaceAll(d.Diff, "\n", "\n  ")
		}
		for _, o := range lockErr.Mismatched {
			res.SchemaLock = append(res.SchemaLock,
				o+": differs from a fresh install (run modhouse schema refresh)"+diffs[o])
		}
	case err != nil:
		return res, err
	}

	return res, nil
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
