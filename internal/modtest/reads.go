package modtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/engine"
)

// rulePublicTested is the model check of contracts of public objects
// (docs/spec/TESTS_FORMAT.md, "Contracts of consumers").
const rulePublicTested = "public_tested"

// takeReads makes the contracts run on one connection, marked so that what they read is
// read back (Suite.Reads); release returns the connection.
func (r *runner) takeReads(ctx context.Context) (func(), error) {
	conn, err := r.s.DB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if r.reads, err = ddl.NewQueryReads(conn); err != nil {
		_ = conn.Close()

		return nil, err
	}
	r.conn = conn

	return func() { _ = conn.Close() }, nil
}

// checkReads reads back what the contracts read (Suite.Reads) and checks it: a consumer
// query reads objects of its module and of its dependencies only, and with rule
// public_tested every public object of the selected modules has a contract by name or
// is read by a contract. Its cases are added to the report.
func (r *runner) checkReads(ctx context.Context, eng *engine.Engine, rep *Report, tests map[string]*moduleTests) error {
	publicTested := eng.RuleEnabled(rulePublicTested)
	if !r.described && !publicTested {
		return nil
	}
	read := make(map[string][]string)
	if r.described {
		var err error
		if read, err = r.reads.Tables(ctx); err != nil {
			return err
		}
	}
	db, err := ddl.CurrentDatabase(ctx, r.s.DB)
	if err != nil {
		return err
	}
	tested := r.contractReads(rep, tests, read, db)
	if !publicTested {
		return nil
	}

	return r.publicTested(eng, rep, tested)
}

// contractReads returns the objects the contracts test, by name or by what they read
// (read, by case; "db.name"), and fails the query of a consumer that reads a module
// outside the dependencies of its own.
func (r *runner) contractReads(rep *Report, tests map[string]*moduleTests, read map[string][]string,
	db string,
) map[string]bool {
	tested := make(map[string]bool)
	for i, m := range r.inv.Modules {
		for _, c := range tests[m.Name].contracts {
			if c.Object != "" {
				tested[c.Object] = true
			}
			var names []string
			for _, t := range read[c.Case] {
				if name, ok := strings.CutPrefix(t, db+"."); ok { // another database: the consumer's business
					tested[name] = true
					names = append(names, name)
				}
			}
			if problems := r.foreignReads(m, c, names); len(problems) > 0 {
				addFailure(&rep.Modules[i], c.Case, strings.Join(problems, "\n"))
			}
		}
	}

	return tested
}

// foreignReads returns the objects of other modules than m and its dependencies that the
// query of a consumer c reads (names, of the current database).
func (r *runner) foreignReads(m engine.InventoryModule, c contract, names []string) []string {
	if c.Consumer == "" {
		return nil
	}
	var out []string
	for _, name := range names {
		if owner := r.inv.Owners[name]; owner != "" && !slices.Contains(m.Allowed, owner) {
			out = append(out, fmt.Sprintf("the query reads %s of module %s, which is not in depends_on of %s: "+
				"add it to module.yaml of %s", name, owner, m.Name, m.Name))
		}
	}

	return out
}

// publicTested adds a case public_tested/<object> for every object of a public layer of
// the selected modules (not skipped by tag): it fails (or warns, by the level of the
// rule) when no contract names it and no contract reads it.
func (r *runner) publicTested(eng *engine.Engine, rep *Report, tested map[string]bool) error {
	public, err := eng.PublicObjects()
	if err != nil {
		return err
	}
	warning := eng.RuleLevel(rulePublicTested) == engine.LevelWarning
	for i := range rep.Modules {
		mr := &rep.Modules[i]
		objects := r.inv.Modules[i].Objects
		for _, name := range slices.Sorted(maps.Keys(public)) {
			if public[name] != mr.Name || !slices.Contains(objects, name) {
				continue
			}
			k := Case{Name: rulePublicTested + "/" + name}
			if !tested[name] {
				k.Failure = fmt.Sprintf("%s of a public layer has no contract and no contract reads it: add "+
					"tests/contracts/%s.csv, or the query of a consumer that reads it", name, name)
			}
			if warning {
				k.Warning, k.Failure = k.Failure, ""
			}
			mr.Cases = append(mr.Cases, k)
		}
	}

	return nil
}

// addFailure adds text to the failure of the case named name.
func addFailure(mr *ModuleReport, name, text string) {
	for i := range mr.Cases {
		if c := &mr.Cases[i]; c.Name == name {
			if c.Failure != "" {
				text = c.Failure + "\n" + text
			}
			c.Failure = text

			return
		}
	}
}
