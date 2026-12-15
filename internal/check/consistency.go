package check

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

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/modtest"
)

// DefaultParallel is the default number of modules checked at the same time.
const DefaultParallel = 4

// NewDatabase creates an empty scratch database and returns a connection to it and a
// function that drops it.
type NewDatabase = engine.NewDatabase

// Consistency checks schema(base) + migrations(head) == schema(head)
// (docs/spec/TESTS_FORMAT.md, "check consistency"): database A gets schema/ of base and
// then the migrations of head, database B gets a fresh install of head;
// their objects are compared as canonical DDL, and the objects of B with schema.lock of
// their modules. By default one pair of databases holds the selected modules with their
// dependencies and every difference is reported for the module of the object; Isolated
// checks each selected module with only its dependencies in a pair of its own. It reads
// no modhouse state.
type Consistency struct {
	// Base and Head hold the modules at the base revision and now.
	Base, Head fs.FS
	// Options are the Engine options of the project (topology, vars, policies, dump).
	Options []engine.Option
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
	// HTTP is the HTTP interface of the tests of migrations (tests/migrations), which
	// run on the upgrade path; required by a project that has them.
	HTTP *modtest.HTTP
	// Update and Write are those of modtest.Suite, for the tests of migrations
	// (check consistency --update).
	Update bool
	Write  func(path string, data []byte) error

	mu      sync.Mutex
	updated []string // the files Update wrote, of every pair of databases (Isolated: at once)
}

func (c *Consistency) addUpdated(paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range paths {
		// With Isolated the test of a dependency runs once per module that installs it.
		if !slices.Contains(c.updated, p) {
			c.updated = append(c.updated, p)
		}
	}
}

// ConsistencyReport is the result of Consistency.
type ConsistencyReport struct {
	// Unchanged is true when Base and Head hold the same files: nothing was checked.
	Unchanged bool                `json:"unchanged,omitempty"`
	Modules   []ModuleConsistency `json:"modules"`
	// Updated are the .csv files of the tests of migrations Update wrote.
	Updated []string `json:"updated,omitempty"`
}

// Err is the verdict of the report: ErrInconsistent for a difference, else
// ErrTestsFailed for a failed test of a migration, else nil.
func (r *ConsistencyReport) Err() error {
	failed := false
	for _, m := range r.Modules {
		if !m.Consistent() {
			return ErrInconsistent
		}
		failed = failed || len(m.TestFailures()) > 0
	}
	if failed {
		return ErrTestsFailed
	}

	return nil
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
	Diff *engine.DiffReport `json:"diff"`
	// SchemaLock lists the problems of schema.lock against Fresh: objects not in
	// schema.lock or with another DDL hash, or a missing schema.lock.
	SchemaLock []string `json:"schema_lock,omitempty"`
	// Contract lists the changes of public objects since the base that break their
	// readers (rule public_contract).
	Contract []string `json:"contract,omitempty"`
	// ContractWarnings are those changes when the level of public_contract is warning:
	// reported, the module stays consistent.
	ContractWarnings []string `json:"contract_warnings,omitempty"`
	// Edited maps an object that differs to its schema file when that file changed since
	// the base: it does not create what the migrations give, so it was edited without
	// a migration (engine.EditHint).
	Edited map[string]string `json:"edited,omitempty"`
	// Roundtrip lists what the Up → Down → Up of the new migrations did not return
	// (rule down_roundtrip); RoundtripWarnings the same when its level is warning: reported,
	// the module stays consistent.
	Roundtrip         []string `json:"roundtrip,omitempty"`
	RoundtripWarnings []string `json:"roundtrip_warnings,omitempty"`
	// Tests are the cases of the tests of its new migrations (tests/migrations), run on
	// the upgrade path: migration/<version>/<query>.
	Tests []modtest.Case `json:"tests,omitempty"`
}

// OK reports whether the module is consistent and the tests of its migrations passed.
func (m *ModuleConsistency) OK() bool {
	return m.Consistent() && len(m.TestFailures()) == 0
}

// Consistent reports whether the module has no difference (Problems but the tests).
func (m *ModuleConsistency) Consistent() bool {
	return m.Diff.OK() && len(m.SchemaLock) == 0 && len(m.Contract) == 0 && len(m.Roundtrip) == 0
}

// TestFailures describes the failed cases of the tests of its migrations, one per item.
func (m *ModuleConsistency) TestFailures() []string {
	var out []string
	for _, c := range m.Tests {
		if c.Failure != "" {
			out = append(out, c.Name+": "+c.Failure)
		}
	}

	return out
}

// Problems describes every difference of the module, one per item: the differences of
// the schema (Differences), then the findings of public_contract and down_roundtrip.
func (m *ModuleConsistency) Problems() []string {
	out := m.Differences()
	for _, p := range m.Contract {
		out = append(out, "public contract: "+p)
	}
	for _, p := range m.Roundtrip {
		out = append(out, "down roundtrip: "+p)
	}
	for _, p := range m.TestFailures() {
		out = append(out, "test of a migration "+p)
	}

	return out
}

// Differences describes how the upgraded schema differs from the fresh install and from
// schema.lock, one per item.
func (m *ModuleConsistency) Differences() []string {
	out := make([]string, 0, len(m.Diff.OnlySource)+len(m.Diff.OnlyTarget)+len(m.Diff.Different)+len(m.Diff.Fires)+
		len(m.SchemaLock))
	for _, n := range m.Diff.OnlySource {
		out = append(out, fmt.Sprintf("object %s: present after upgrade but missing in the fresh schema", n))
	}
	for _, n := range m.Diff.OnlyTarget {
		out = append(out, fmt.Sprintf("object %s: missing after upgrade but present in the fresh schema", n))
	}
	for _, d := range m.Diff.Different {
		p := fmt.Sprintf("object %s: DDL mismatch (- upgrade, + fresh)\n  %s", d.Object,
			strings.ReplaceAll(d.Diff, "\n", "\n  "))
		if ddl.NullableOnly(d.Source, d.Target) {
			p += "\n  " + ddl.NullableFact
		}
		out = append(out, p)
	}
	for _, f := range m.Diff.Fires {
		out = append(out, fmt.Sprintf("view %s: fires on %s after upgrade but on %s in the fresh schema (the DDL "+
			"does not show it: system.tables.dependencies_table)", f.View, tableList(f.Source), tableList(f.Target)))
	}
	for _, o := range slices.Sorted(maps.Keys(m.Edited)) {
		out = append(out, fmt.Sprintf("object %s: %s changed since the base and does not create what the "+
			"migrations give: %s", o, m.Edited[o], engine.EditHint))
	}
	for _, p := range m.SchemaLock {
		out = append(out, "schema.lock: "+p)
	}

	return out
}

// Warnings describes the findings of the module that do not fail it, one per item.
func (m *ModuleConsistency) Warnings() []string {
	out := make([]string, 0, len(m.ContractWarnings)+len(m.RoundtripWarnings))
	for _, p := range m.ContractWarnings {
		out = append(out, "warning: public contract: "+p)
	}
	for _, p := range m.RoundtripWarnings {
		out = append(out, "warning: down roundtrip: "+p)
	}

	return out
}

func tableList(tables []string) string {
	if len(tables) == 0 {
		return "no table"
	}

	return strings.Join(tables, ", ")
}

// ErrNoScratch is returned by Check without NewDatabase.
var ErrNoScratch = errcode.New("unexpected", "consistency needs scratch databases (NewDatabase)")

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
	eng, err := engine.New(nil, c.Head, c.Options...)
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
	} else if _, err := eng.Inventory(engine.Modules(modules...)); err != nil {
		return nil, err
	}

	if !c.Isolated {
		var drops []func() error
		results, err := c.compare(ctx, modules, "", &drops)
		err = errors.Join(err, dropAll(drops))
		if err != nil {
			return nil, err
		}

		return &ConsistencyReport{Modules: results, Updated: c.updated}, nil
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

	return &ConsistencyReport{Modules: results, Updated: c.updated}, nil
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
	opts := []engine.RunOption{engine.Modules(modules...), engine.SkipTags(c.SkipTags...)}
	head, err := engine.New(nil, c.Head, c.Options...)
	if err != nil {
		return nil, err
	}
	inv, err := head.Inventory(opts...)
	if err != nil {
		return nil, err
	}
	ct, err := newContract(head, c.Base)
	if err != nil {
		return nil, err
	}
	var (
		mu sync.Mutex
		mt *modtest.MigrationTests // of the upgrade path
	)
	// install creates a scratch database and installs base (nil: none), then Head,
	// recording which module created each object; with base and public objects, the
	// columns of the base are read before Head.
	install := func(base fs.FS, owners map[string]string) (*sql.DB, *engine.Engine, error) {
		db, drop, err := c.NewDatabase(ctx)
		if err != nil {
			return nil, nil, err
		}
		mu.Lock()
		*drops = append(*drops, drop)
		mu.Unlock()
		eng, err := engine.New(db, c.Head, c.Options...)
		if err != nil {
			return nil, nil, err
		}
		iopts := append(slices.Clone(opts), engine.BaseFS(base), engine.Owners(owners))
		if base != nil {
			if mt, err = c.migrationTests(ctx, db); err != nil {
				return nil, nil, err
			}
			iopts = append(iopts, engine.AroundMigration(mt.Around))
		}
		if base != nil && ct != nil {
			iopts = append(iopts, engine.AfterBase(func(ctx context.Context) error {
				cols, err := columns(ctx, db)
				ct.base = cols

				return err
			}))
		}
		err = eng.InstallScratch(ctx, iopts...)

		return db, eng, err
	}
	upgradeOwners, freshOwners := make(map[string]string), make(map[string]string)
	var (
		upgrade, fresh       *sql.DB
		eng, freshEng        *engine.Engine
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
	rep := newReports(inv, into)
	c.addUpdated(rep.addTests(mt))
	owner := func(object string) *ModuleConsistency {
		return rep.of(cmp.Or(inv.Owners[object], freshOwners[object], upgradeOwners[object]))
	}
	if err := rep.addLock(head.CheckMigrationBoundary(opts...)); err != nil {
		return nil, err
	}
	diff, err := rep.comparePrepared(ctx, upgrade, fresh, freshEng, opts, owner, freshOwners)
	if err != nil {
		return nil, err
	}
	edited, err := editedFiles(head, c.Base)
	if err != nil {
		return nil, err
	}
	rep.addEdited(diff, owner, edited)
	if err := rep.addContract(ctx, ct, fresh); err != nil {
		return nil, err
	}

	owners := []map[string]string{freshOwners, upgradeOwners}
	if err := c.downRoundtrip(ctx, head, inv, eng, upgrade, fresh, opts, owners, rep.of, drops); err != nil {
		return nil, fmt.Errorf("down roundtrip: %w", err)
	}

	return rep.list, nil
}

// comparePrepared compares two already prepared databases and the target model.
// The caller owns database creation, migration history and cleanup.
// Ownership is supplied by the source adapter, not inferred from migration SQL here.
func (r *reports) comparePrepared(ctx context.Context, source, target *sql.DB, targetEngine *engine.Engine,
	opts []engine.RunOption, owner func(string) *ModuleConsistency, targetOwners map[string]string,
) (*engine.DiffReport, error) {
	diff, err := engine.Diff(ctx, source, target)
	if err != nil {
		return nil, err
	}
	r.addDiff(diff, owner, targetOwners)
	if err := r.addLock(targetEngine.CheckCatalogLock(ctx, opts...)); err != nil {
		return nil, err
	}

	return diff, nil
}

// migrationTests loads the tests of the migrations for the upgrade path into db; with
// none, its Around runs the migrations alone.
func (c *Consistency) migrationTests(ctx context.Context, db *sql.DB) (*modtest.MigrationTests, error) {
	mt, err := modtest.NewMigrationTests(ctx, db, c.Head, c.Options, c.HTTP, c.Update, c.Write)
	if mt == nil && err == nil {
		mt = &modtest.MigrationTests{}
	}

	return mt, err
}

// downRoundtrip runs rule down_roundtrip (unless disabled, or without a base) on the
// databases of compare; owners are the owners of the objects of the fresh and the
// upgraded install.
func (c *Consistency) downRoundtrip(ctx context.Context, head *engine.Engine, inv *engine.Inventory,
	eng *engine.Engine, upgrade, fresh *sql.DB, opts []engine.RunOption, owners []map[string]string,
	of func(string) *ModuleConsistency, drops *[]func() error,
) error {
	if c.Base == nil || !head.RuleEnabled(ruleRoundtrip) {
		return nil
	}
	installed := make([]string, 0, len(inv.Modules))
	for _, m := range inv.Modules {
		installed = append(installed, m.Name)
	}
	from, err := roundtripFrom(head, c.Base, c.Options, installed)
	if err != nil || len(from) == 0 {
		return err
	}
	warning := head.RuleLevel(ruleRoundtrip) == engine.LevelWarning

	return c.roundtrip(ctx, roundtrip{
		from: from, upgrade: upgrade, fresh: fresh, eng: eng, opts: opts,
		owner: func(o string) string { return cmp.Or(inv.Owners[o], owners[0][o], owners[1][o]) },
		findings: func(module, problem string) {
			m := of(module)
			if warning {
				m.RoundtripWarnings = append(m.RoundtripWarnings, problem)
			} else {
				m.Roundtrip = append(m.Roundtrip, problem)
			}
		},
	}, drops)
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

// addContract adds the findings of rule public_contract (ct nil: not run) against the
// columns of the fresh install.
func (r *reports) addContract(ctx context.Context, ct *contract, fresh *sql.DB) error {
	if ct == nil {
		return nil
	}
	cols, err := columns(ctx, fresh)
	if err != nil {
		return err
	}
	for module, ps := range ct.problems(cols) {
		m := r.of(module)
		if ct.warning {
			m.ContractWarnings = append(m.ContractWarnings, ps...)
		} else {
			m.Contract = append(m.Contract, ps...)
		}
	}

	return nil
}

// addTests adds the cases of the tests of migrations to their modules and returns the
// files their Update wrote.
func (r *reports) addTests(mt *modtest.MigrationTests) []string {
	if mt == nil {
		return nil
	}
	for module, cases := range mt.Cases {
		m := r.of(module)
		m.Tests = append(m.Tests, cases...)
	}

	return mt.Updated()
}

// reports holds the results of compare, one per module.
type reports struct {
	list  []ModuleConsistency
	index map[string]int
	into  string
}

func newReports(inv *engine.Inventory, into string) *reports {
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
		r.list = append(r.list, ModuleConsistency{Name: n, Diff: &engine.DiffReport{
			OnlySource: []string{}, OnlyTarget: []string{}, Different: []engine.DDLDiff{},
			Fires: []engine.FiresDiff{}, Unverified: []string{},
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
func (r *reports) addDiff(diff *engine.DiffReport, owner func(string) *ModuleConsistency,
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
	for _, f := range diff.Fires {
		m := owner(f.View)
		m.Diff.Fires = append(m.Diff.Fires, f)
		differs[f.View] = true
	}
	for _, n := range diff.Unverified {
		m := owner(n)
		m.Diff.Unverified = append(m.Diff.Unverified, n)
	}
	for n := range fresh {
		if !differs[n] {
			owner(n).Diff.Matching++
		}
	}
}

// addEdited records the objects that differ whose schema file changed since the base.
func (r *reports) addEdited(diff *engine.DiffReport, owner func(string) *ModuleConsistency,
	edited map[string]string,
) {
	objects := slices.Concat(diff.OnlySource, diff.OnlyTarget)
	for _, d := range diff.Different {
		objects = append(objects, d.Object)
	}
	for _, f := range diff.Fires {
		objects = append(objects, f.View)
	}
	for _, o := range objects {
		if p, ok := edited[o]; ok {
			m := owner(o)
			if m.Edited == nil {
				m.Edited = make(map[string]string)
			}
			m.Edited[o] = p
		}
	}
}

// editedFiles maps the object of every schema file of head that is new or differs from
// the file of base at the same path to that path.
func editedFiles(head *engine.Engine, base fs.FS) (map[string]string, error) {
	p, err := head.Load()
	if err != nil {
		return nil, err
	}
	out := make(map[string]string)
	for _, m := range p.Modules {
		for _, f := range m.Schema {
			old, err := fs.ReadFile(base, f.Path)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if err != nil || !bytes.Equal(old, f.Content) {
				out[f.Stem()] = f.Path
			}
		}
	}

	return out, nil
}

// addLock adds the result of CheckSchemaLock; other errors are returned.
func (r *reports) addLock(err error) error {
	var lockErr *engine.SchemaLockError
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
	for _, s := range lockErr.Stale {
		module, path, _ := strings.Cut(s, "/")
		res := r.of(module)
		res.SchemaLock = append(res.SchemaLock, path+": not included by schema.lock: its change is in no schema "+
			"file (run modhouse schema refresh)")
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
		if d.Type()&fs.ModeSymlink != 0 {
			// The folder of a consumer, or a link to nothing (rule test_layout): not the
			// schema.
			if info, err := fs.Stat(fsys, p); err != nil || info.IsDir() {
				return nil //nolint:nilerr // see above
			}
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
