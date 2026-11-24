package rules

import (
	"bytes"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// fileEncoding: an SQL file is valid UTF-8. The server executes a statement with invalid
// UTF-8 in a literal (it stores the bytes), so it is not a project error; an editor or a
// diff shows such a file garbled, and the bytes reach the data.
type fileEncoding struct{}

func (fileEncoding) Name() string { return "file_encoding" }

func (fileEncoding) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, f := range m.SQLFiles() {
			if utf8.Valid(f.Content) {
				continue
			}
			out = append(out, Violation{
				Module: m.Name, Path: f.Path, Line: invalidLine(f.Content),
				Message: "the file is not valid UTF-8: save it as UTF-8",
			})
		}
	}

	return out
}

// invalidLine returns the line of the first byte that is not valid UTF-8.
func invalidLine(b []byte) int {
	at := 0
	for at < len(b) {
		r, size := utf8.DecodeRune(b[at:])
		if r == utf8.RuneError && size <= 1 {
			break
		}
		at += size
	}

	return bytes.Count(b[:at], []byte("\n")) + 1
}

// emptyMigration: a migration has a statement in its Up section. One without is
// executed and journaled as applied, so a forgotten body silently counts as done. An
// empty Down is not reported: like a missing one, it stops a rollback.
type emptyMigration struct{}

func (emptyMigration) Name() string { return "empty_migration" }

func (emptyMigration) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		for _, mig := range m.Migrations {
			if !hasUp(c.Statements(&mig.File)) {
				out = append(out, Violation{
					Module: m.Name, Path: mig.Path,
					Message: "the migration has no statement in its Up section: it is journaled as applied " +
						"and does nothing",
				})
			}
		}
	}

	return out
}

func hasUp(stmts []sqlfile.Statement) bool {
	for _, s := range stmts {
		if s.Section == sqlfile.Up {
			return true
		}
	}

	return false
}

// testLayout: every file under tests/ has a place in the layout of the tests
// (docs/spec/TESTS_FORMAT.md). modhouse test reads only that layout, so a file outside
// it (a typo in an extension, a contract in the YAML of before, a stray file) would
// silently test nothing.
type testLayout struct{}

func (testLayout) Name() string { return "test_layout" }

func (testLayout) Check(c *Context) []Violation {
	var out []Violation
	for _, m := range c.Project.Modules {
		tests := path.Join(m.Dir, project.TestsDir)
		for _, p := range m.Tests {
			if msg := testFileProblem(m, strings.TrimPrefix(p, tests+"/")); msg != "" {
				out = append(out, Violation{Module: m.Name, Path: p, Message: msg})
			}
		}
	}

	return out
}

// testFileProblem says why the file rel (relative to tests/) has no place in the
// layout; "" when it has one.
func testFileProblem(m *project.Module, rel string) string {
	folder, name, _ := strings.Cut(rel, "/")
	switch folder {
	case project.ContractsDir:
		stem, ext := strings.TrimSuffix(name, path.Ext(name)), path.Ext(name)
		switch {
		case strings.Contains(name, "/"), ext != ".csv" && ext != ".sql":
			return "not a file of a contract: a contract is tests/contracts/<object>.csv (name,type) " +
				"with an optional <object>.sql, the query of a parameterised view"
		case ext == ".sql" && !slices.Contains(m.Contracts, stem):
			return "a query of a contract without its columns: add tests/contracts/" + stem + ".csv"
		}

		return ""
	case project.ScenariosDir:
		return ""
	}

	return "not a file of the tests: tests/ holds contracts/ and scenarios/"
}
