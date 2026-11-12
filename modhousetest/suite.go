// Package modhousetest runs the database-level tests of a modhouse project against an
// installed database (docs/spec/TESTS_FORMAT.md): smoke, contracts, scenarios and layer
// dependencies (Suite), and the schema / migration consistency check (Consistency).
// It reads no modhouse state: the schema may have been created by any migrator.
//
// Project runs every check of a project the way `modhouse check` does (validate, a
// fresh install, the Suite, Consistency). From a Go test of the project call RunProject
// (every check) or Run (the Suite); Project.Check, Suite.Execute and Consistency.Check
// return a report instead (the CLI).
package modhousetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/project"
)

// DefaultTimeout is the default time limit of the tests of one module.
const DefaultTimeout = 10 * time.Minute

// cleanupTimeout bounds a scenario's teardown, also after a failure or a timeout.
const cleanupTimeout = 2 * time.Minute

// ErrScenariosNotAllowed is returned before anything runs when a selected module has
// scenarios and the database is not a test environment.
var ErrScenariosNotAllowed = errors.New("scenarios truncate tables and load fixtures: they run only with " +
	"test_environment: true (use --no-scenarios for the read-only checks)")

// Suite is a test run.
type Suite struct {
	// DB is the database where the modules are installed.
	DB *sql.DB
	// FS holds the modules, as for modhouse.New.
	FS fs.FS
	// Options are the Engine options of the project (policies, groups, root module name).
	Options []modhouse.Option
	// Modules selects modules (with their dependencies); empty = all.
	Modules []string
	// SkipTags skips schema objects with these tags (and what references them): smoke
	// does not expect them.
	SkipTags []string
	// NoScenarios runs only the read-only checks: smoke, contracts, layer dependencies.
	NoScenarios bool
	// TestEnvironment allows scenarios.
	TestEnvironment bool
	// HTTP is the HTTP interface used by expected_json_file checks.
	HTTP *HTTP
	// Timeout limits the tests of one module; zero means DefaultTimeout.
	Timeout time.Duration
}

// Report is the result of a Suite.
type Report struct {
	Modules []ModuleReport `json:"modules"`
}

// ModuleReport lists the test cases of a module.
type ModuleReport struct {
	Name  string `json:"name"`
	Cases []Case `json:"cases"`
}

// Case is a test case: smoke/<object>, contract/<table>/<check>,
// scenario/<scenario>/<check> or layer/<object>.
type Case struct {
	Name string `json:"name"`
	// Failure is empty for a passed case.
	Failure string `json:"failure,omitempty"`
	// Skipped is the reason a case could not be checked on this server (it is not a
	// failure).
	Skipped string `json:"skipped,omitempty"`
}

// Failures returns the number of failed cases.
func (r *Report) Failures() int {
	n := 0
	for _, m := range r.Modules {
		for _, c := range m.Cases {
			if c.Failure != "" {
				n++
			}
		}
	}

	return n
}

// Skips returns the number of skipped cases.
func (r *Report) Skips() int {
	n := 0
	for _, m := range r.Modules {
		for _, c := range m.Cases {
			if c.Skipped != "" {
				n++
			}
		}
	}

	return n
}

// OK reports whether no case failed.
func (r *Report) OK() bool { return r.Failures() == 0 }

// Run executes the suite inside a Go test: every module and case becomes a subtest.
// An error that prevents the run fails the test.
func Run(t *testing.T, s *Suite) {
	t.Helper()
	rep, err := s.Execute(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rep.subtests(t)
}

// subtests reports every module and case as a subtest.
func (r *Report) subtests(t *testing.T) {
	t.Helper()
	for _, m := range r.Modules {
		t.Run(m.Name, func(t *testing.T) {
			for _, c := range m.Cases {
				t.Run(c.Name, func(t *testing.T) {
					if c.Failure != "" {
						t.Error(c.Failure)
					}
					if c.Skipped != "" {
						t.Skip(c.Skipped)
					}
				})
			}
		})
	}
}

// Execute runs the tests of the selected modules in install order: smoke, contracts,
// scenarios (unless NoScenarios), layer dependencies. Test failures are in the report;
// an error means the run could not be done (bad test files, no connection,
// ErrScenariosNotAllowed).
func (s *Suite) Execute(ctx context.Context) (*Report, error) {
	eng, err := modhouse.New(nil, s.FS, s.Options...)
	if err != nil {
		return nil, err
	}
	opts := []modhouse.RunOption{modhouse.Modules(s.Modules...), modhouse.SkipTags(s.SkipTags...)}
	inv, err := eng.Inventory(opts...)
	if err != nil {
		return nil, err
	}
	tests := make(map[string]*moduleTests, len(inv.Modules))
	for _, m := range inv.Modules {
		if tests[m.Name], err = loadTests(s.FS, m.Dir); err != nil {
			return nil, fmt.Errorf("module %s: %w", m.Name, err)
		}
		if len(tests[m.Name].scenarios) > 0 && !s.NoScenarios && !s.TestEnvironment {
			return nil, fmt.Errorf("module %s: %w", m.Name, ErrScenariosNotAllowed)
		}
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
	if eng.RuleEnabled(project.RuleLayerDependencies) {
		if deps, err = ddl.ReadGraph(ctx, s.DB); err != nil {
			return nil, err
		}
	}

	r := &runner{s: s, inv: inv}
	rep := &Report{}
	for _, m := range inv.Modules {
		mr := ModuleReport{Name: m.Name, Cases: []Case{}}
		err := r.module(ctx, &mr, m, tests[m.Name], existing, deps)
		rep.Modules = append(rep.Modules, mr)
		if err != nil {
			return rep, err
		}
	}

	return rep, nil
}

// runner runs the tests of one Suite.
type runner struct {
	s   *Suite
	inv *modhouse.Inventory
}

func (r *runner) module(ctx context.Context, mr *ModuleReport, m modhouse.InventoryModule, t *moduleTests,
	existing map[string]bool, deps *ddl.Graph, // nil: layer_dependencies is disabled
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
		mr.Cases = append(mr.Cases, r.contract(ctx, c)...)
	}
	if !r.s.NoScenarios {
		for _, sc := range t.scenarios {
			mr.Cases = append(mr.Cases, r.scenario(ctx, sc)...)
		}
	}
	if deps != nil {
		mr.Cases = append(mr.Cases, r.layers(m, deps)...)
	}

	return ctx.Err()
}

// layers checks that every object of the module depends only on objects of the module
// and of its transitive depends_on, and on no object of another private module. The
// dependencies are the references of the object graph (docs/spec/TESTS_FORMAT.md,
// "Layer dependencies"); an object with a reference the graph cannot resolve (declared
// opaque) is skipped with the reason.
func (r *runner) layers(m modhouse.InventoryModule, g *ddl.Graph) []Case {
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
				problems = append(problems, fmt.Sprintf("layer violation: object %s (module %s) depends on %s owned "+
					"by %s — not declared in depends_on", obj, m.Name, dep, owner))
			case r.inv.Private[owner]:
				problems = append(problems, fmt.Sprintf("layer violation: object %s (module %s) depends on %s owned "+
					"by private module %s", obj, m.Name, dep, owner))
			}
		}
		k := Case{Name: "layer/" + obj, Failure: strings.Join(problems, "\n")}
		if len(o.Refusals) > 0 && k.Failure == "" {
			k.Skipped = "a reference cannot be resolved statically: " + o.Refusals[0].What
		}
		out = append(out, k)
	}

	return out
}
