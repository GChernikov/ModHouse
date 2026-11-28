package rules

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strconv"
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
		files := make(map[string]bool, len(m.Tests))
		for _, p := range m.Tests {
			files[strings.TrimPrefix(p, tests+"/")] = true
		}
		for _, p := range m.Tests {
			if msg := testFileProblem(m, files, strings.TrimPrefix(p, tests+"/")); msg != "" {
				out = append(out, Violation{Module: m.Name, Path: p, Message: msg})
			}
		}
		for _, c := range m.Consumers {
			if c.Problem != "" {
				out = append(out, Violation{Module: m.Name, Path: c.Dir, Message: "the folder of consumer " + c.Name +
					" cannot be read: " + c.Problem})
			}
		}
	}

	return out
}

// The extensions of the files of tests/.
const (
	extCSV    = ".csv"
	extSQL    = ".sql"
	extParams = ".params"
)

// givenFile is the name of a file of given/: a number, _, a name (the table of a data
// file).
var givenFile = regexp.MustCompile(`^[0-9]+_[^/]+\.(csv|jsonl|sql)$`)

// testFileProblem says why the file rel (relative to tests/, files holding them all)
// has no place in the layout; "" when it has one.
func testFileProblem(m *project.Module, files map[string]bool, rel string) string {
	folder, rest, _ := strings.Cut(rel, "/")
	ext := path.Ext(rest)
	stem := strings.TrimSuffix(rel, ext)
	switch folder {
	case project.ContractsDir:
		if strings.Contains(rest, "/") {
			return consumerFileProblem(files, rel)
		}
		switch {
		case ext != extCSV && ext != extSQL:
			return "not a file of a contract: a contract is tests/contracts/<object>.csv (name,type) " +
				"with an optional <object>.sql, the query of a parameterised view, or a folder of a consumer"
		case ext == extSQL && !slices.Contains(m.Contracts, path.Base(stem)):
			return "a query of a contract without its columns: add " + path.Base(stem) + extCSV
		}

		return ""
	case project.ScenariosDir:
		return scenarioFileProblem(files, rel)
	case project.MigrationsDir:
		version, _, _ := strings.Cut(rest, "/")
		if !slices.ContainsFunc(m.Migrations, func(mig *project.Migration) bool {
			return mig.Valid && strconv.FormatInt(mig.Version, 10) == version
		}) {
			return "a test of migration " + version + ", which the module does not have: a migration " +
				"renamed by hand loses its test; rename tests/migrations/" + version + " too"
		}

		return scenarioFileProblem(files, rel)
	}

	return "not a file of the tests: tests/ holds contracts/, scenarios/ and migrations/"
}

// consumerFileProblem: a file of tests/contracts/<consumer>/ is <name>.sql, the query
// the consumer runs, with its optional <name>.csv (the columns) and <name>.params (the
// values of its parameters).
func consumerFileProblem(files map[string]bool, rel string) string {
	const hint = "not a file of a consumer: a consumer's folder holds <name>.sql, the query it runs, with an " +
		"optional <name>.csv (name,type) and <name>.params (name,value), one level"
	parts := strings.Split(rel, "/")
	if len(parts) != 3 {
		return hint
	}
	ext := path.Ext(parts[2])
	stem := strings.TrimSuffix(rel, ext)
	switch ext {
	case extSQL:
		return ""
	case extCSV, extParams:
		if !files[stem+extSQL] {
			return "a file of a query that is not there: add " + path.Base(stem) + extSQL + ", the query"
		}

		return ""
	}

	return hint
}

// scenarioFileProblem: a file of tests/scenarios/<name>/ (or tests/migrations/<version>/)
// is given/NN_<name>.csv, .jsonl
// or .sql, expect/<query>.sql with its <query>.csv or <query>.error, or teardown.sql.
func scenarioFileProblem(files map[string]bool, rel string) string {
	parts := strings.Split(rel, "/")
	const hint = "not a file of a scenario: a scenario is given/NN_<table>.csv, .jsonl or .sql, " +
		"expect/<query>.sql with <query>.csv or <query>.error, and teardown.sql"
	switch {
	case len(parts) == 3 && parts[2] == "teardown.sql":
		return ""
	case len(parts) != 4:
		return hint
	case parts[2] == "given":
		if !givenFile.MatchString(parts[3]) {
			return hint
		}

		return ""
	case parts[2] != "expect":
		return hint
	}
	ext := path.Ext(rel)
	stem := strings.TrimSuffix(rel, ext)
	switch ext {
	case extSQL:
		switch {
		case files[stem+extCSV] && files[stem+".error"]:
			return "a query with both a .csv and an .error: keep one"
		case !files[stem+extCSV] && !files[stem+".error"]:
			return "a query without its result: run modhouse test --update, or write " + path.Base(stem) + ".error"
		}
	case extCSV, ".error":
		if !files[stem+extSQL] {
			return "a result without its query: add " + path.Base(stem) + ".sql"
		}
	default:
		return hint
	}

	return ""
}
