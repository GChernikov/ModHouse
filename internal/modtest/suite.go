// Package modtest runs the tests of the modules of a project against an installed
// database (docs/spec/TESTS_FORMAT.md, `modhouse test`): smoke, contracts, scenarios and
// layer dependencies. It reads no modhouse state: the schema may have been created by any
// migrator.
package modtest

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
)

// DefaultTimeout is the default time limit of the tests of one module.
const DefaultTimeout = 10 * time.Minute

// cleanupTimeout bounds a scenario's teardown, also after a failure or a timeout.
const cleanupTimeout = 2 * time.Minute

// ErrNoHTTP is returned before anything runs when a selected module has scenarios and
// no HTTP interface is configured.
var ErrNoHTTP = errcode.New("config_invalid",
	"scenarios run over the HTTP interface: set connection.http_url (or use --no-scenarios)")

// ErrScenariosNotAllowed is returned before anything runs when a selected module has
// scenarios and the database is not a test environment.
var ErrScenariosNotAllowed = errcode.New("config_invalid",
	"scenarios truncate tables and load data: they run only with "+
		"test_environment: true (use --no-scenarios for the read-only checks)")

// Suite is a test run.
type Suite struct {
	// DB is the database where the modules are installed.
	DB *sql.DB
	// FS holds the modules, as for engine.New.
	FS fs.FS
	// Options are the Engine options of the project (policies, groups, root module name).
	Options []engine.Option
	// Modules selects modules (with their dependencies); empty = all.
	Modules []string
	// SkipTags skips schema objects with these tags (and what references them): smoke
	// does not expect them.
	SkipTags []string
	// NoScenarios runs only the read-only checks: smoke, contracts, layer dependencies.
	NoScenarios bool
	// TestEnvironment allows scenarios.
	TestEnvironment bool
	// HTTP is the HTTP interface of the scenarios; required when they run.
	HTTP *HTTP
	// Update writes the result of each query of expect/ that has no .error, run twice
	// and refused when the two differ, into its .csv with Write (modhouse test --update).
	Update bool
	// Write writes a file of FS by its path; required with Update.
	Write func(path string, data []byte) error
	// Timeout limits the tests of one module; zero means DefaultTimeout.
	Timeout time.Duration
}

// Report is the result of a Suite.
type Report struct {
	Modules []ModuleReport `json:"modules"`
	// Updated are the .csv files Update wrote.
	Updated []string `json:"updated,omitempty"`
}

// ModuleReport lists the test cases of a module.
type ModuleReport struct {
	Name  string `json:"name"`
	Cases []Case `json:"cases"`
}

// Case is a test case: smoke/<object>, contract/<object>,
// scenario/<scenario>/<query> or dependencies/<object>.
type Case struct {
	Name string `json:"name"`
	// Failure is empty for a passed case.
	Failure string `json:"failure,omitempty"`
	// Skipped is the reason a case could not be checked on this server (it is not a
	// failure).
	Skipped string `json:"skipped,omitempty"`
	// Warning is what a check of level warning found (module_dependencies): the case
	// passes.
	Warning string `json:"warning,omitempty"`
}

// Failures returns the number of failed cases.
func (r *Report) Failures() int { return r.count(func(c Case) bool { return c.Failure != "" }) }

// Skips returns the number of skipped cases.
func (r *Report) Skips() int { return r.count(func(c Case) bool { return c.Skipped != "" }) }

func (r *Report) count(f func(Case) bool) int {
	n := 0
	for _, m := range r.Modules {
		for _, c := range m.Cases {
			if f(c) {
				n++
			}
		}
	}

	return n
}

// OK reports whether no case failed.
func (r *Report) OK() bool { return r.Failures() == 0 }

// Execute runs the tests of the selected modules in install order: smoke, contracts,
// scenarios (unless NoScenarios), layer dependencies. Test failures are in the report;
// an error means the run could not be done (bad test files, no connection,
// ErrScenariosNotAllowed).
func (s *Suite) Execute(ctx context.Context) (*Report, error) {
	eng, err := engine.New(nil, s.FS, s.Options...)
	if err != nil {
		return nil, err
	}
	opts := []engine.RunOption{engine.Modules(s.Modules...), engine.SkipTags(s.SkipTags...)}
	inv, err := eng.Inventory(opts...)
	if err != nil {
		return nil, err
	}
	tests := make(map[string]*moduleTests, len(inv.Modules))
	scenarios := false
	for _, m := range inv.Modules {
		if tests[m.Name], err = loadTests(s.FS, m.Dir); err != nil {
			return nil, fmt.Errorf("module %s: %w", m.Name, err)
		}
		if len(tests[m.Name].scenarios) == 0 || s.NoScenarios {
			continue
		}
		switch {
		case !s.TestEnvironment:
			return nil, fmt.Errorf("module %s: %w", m.Name, ErrScenariosNotAllowed)
		case s.HTTP == nil || s.HTTP.URL == "":
			return nil, fmt.Errorf("module %s: %w", m.Name, ErrNoHTTP)
		}
		scenarios = true
	}
	tables, err := ddl.Tables(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]bool, len(tables))
	for _, t := range tables {
		existing[t.Name] = true
	}
	var deps *ddl.Graph
	if eng.RuleEnabled(project.RuleModuleDependencies) {
		if deps, err = ddl.ReadGraph(ctx, s.DB); err != nil {
			return nil, err
		}
	}

	r := &runner{s: s, inv: inv, depsWarn: eng.RuleLevel(project.RuleModuleDependencies) == engine.LevelWarning}
	if scenarios {
		// The scenarios read and write the database of DB, over HTTP.
		if r.database, err = ddl.CurrentDatabase(ctx, s.DB); err != nil {
			return nil, err
		}
	}
	rep := &Report{}
	for _, m := range inv.Modules {
		mr := ModuleReport{Name: m.Name, Cases: []Case{}}
		err := r.module(ctx, &mr, m, tests[m.Name], existing, deps)
		rep.Modules = append(rep.Modules, mr)
		rep.Updated = r.updated
		if err != nil {
			return rep, err
		}
	}

	return rep, nil
}

// runner runs the tests of one Suite.
type runner struct {
	s   *Suite
	inv *engine.Inventory
	// depsWarn: the level of module_dependencies is warning, its findings do not fail.
	depsWarn bool
	// database is the database of the scenarios over HTTP.
	database string
	// updated are the files Update wrote.
	updated []string
}

func (r *runner) module(ctx context.Context, mr *ModuleReport, m engine.InventoryModule, t *moduleTests,
	existing map[string]bool, deps *ddl.Graph, // nil: module_dependencies is disabled
) error {
	timeout := r.s.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	for _, o := range m.Objects {
		c := Case{Name: "smoke/" + o}
		if !existing[o] {
			c.Failure = fmt.Sprintf("schema object %q not found in the database", o)
		}
		mr.Cases = append(mr.Cases, c)
	}
	for _, c := range t.contracts {
		mr.Cases = append(mr.Cases, r.contract(ctx, c))
	}
	if !r.s.NoScenarios {
		for _, sc := range t.scenarios {
			cases, _ := r.scenario(ctx, sc, nil) // no step between: no error
			mr.Cases = append(mr.Cases, cases...)
		}
	}
	if deps != nil {
		mr.Cases = append(mr.Cases, r.dependencies(m, deps)...)
	}

	return ctx.Err()
}

// dependencies checks that every object of the module depends only on objects of the
// module and of its transitive depends_on, and of those only on the objects their
// exposes list names (module.yaml exposes; every object without one): rule
// module_dependencies. The dependencies are the references of the object graph
// (docs/spec/TESTS_FORMAT.md, "Module dependencies"); an object with a reference the
// graph cannot resolve (declared opaque) is skipped with the reason.
func (r *runner) dependencies(m engine.InventoryModule, g *ddl.Graph) []Case {
	var out []Case
	for _, obj := range g.Names() {
		o := g.Objects[obj]
		if r.inv.Owners[obj] != m.Name || len(o.Refs) == 0 && len(o.Refusals) == 0 {
			continue
		}
		var problems []string
		for _, dep := range o.RefNames() {
			owner, ok := r.inv.Owners[dep]
			switch {
			case !ok || owner == m.Name:
			case !slices.Contains(m.Allowed, owner):
				problems = append(problems, fmt.Sprintf("object %s of module %s depends on %s of module %s: "+
					"%s is not in depends_on of %s", obj, m.Name, dep, owner, owner, m.Name))
			case !r.exposes(owner, dep):
				problems = append(problems, fmt.Sprintf("object %s of module %s depends on %s of module %s: "+
					"%s does not expose %s", obj, m.Name, dep, owner, owner, dep))
			}
		}
		k := Case{Name: "dependencies/" + obj, Failure: strings.Join(problems, "\n")}
		if r.depsWarn {
			k.Warning, k.Failure = k.Failure, ""
		}
		if len(o.Refusals) > 0 && k.Failure == "" && k.Warning == "" {
			k.Skipped = "a reference cannot be resolved statically: " + o.Refusals[0].What
		}
		out = append(out, k)
	}

	return out
}

// exposes reports whether module owner lets other modules read its object name.
func (r *runner) exposes(owner, name string) bool {
	exposed, ok := r.inv.Exposes[owner]

	return !ok || slices.Contains(exposed, name)
}
