package modtest

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// ErrInvalidTest is returned for a test file that cannot be used.
var ErrInvalidTest = errcode.New("project_invalid", "invalid test file")

// contract is tests/contracts/<object>.csv with its optional query
// (docs/spec/TESTS_FORMAT.md, "Contracts"), or the query of a consumer,
// tests/contracts/<consumer>/<name>.sql with its optional columns and parameters
// ("Contracts of consumers").
type contract struct {
	// Case is the name of its case: contract/<object> or contract/<consumer>/<name>.
	Case string
	// Object is the object of a contract by object; "" for a consumer's.
	Object string
	// Consumer is the folder of a consumer's contract; "" for a contract by object.
	Consumer string
	// Columns are the columns required, when HasColumns.
	Columns    []column
	HasColumns bool
	// Query is the query described: <object>.sql of a parameterised view ("" for none:
	// the object is described), or the query of a consumer.
	Query string
	// Params are the values of the parameters of <name>.params.
	Params map[string]string
	// Problem is why the folder of a consumer cannot be read: the case fails with it.
	Problem string
}

type column struct {
	Name string
	Type string
}

// scenario is a folder tests/scenarios/<name> (docs/spec/TESTS_FORMAT.md, "Scenarios").
type scenario struct {
	Name string
	// Case is the name of its case: scenario/<name>, or migration/<version> for the test
	// of a migration (tests/migrations/<version>).
	Case string
	Dir  string
	// Given are the files of given/ in the order of their names.
	Given []string
	// Expect are the queries of expect/ in the order of their names.
	Expect []expectation
	// Teardown is teardown.sql, "" for none.
	Teardown string
}

// expectation is expect/<name>.sql with its result: <name>.csv or <name>.error.
type expectation struct {
	Name  string
	Path  string // of the .sql
	Query string
	// CSV is the expected result, when HasCSV.
	CSV    string
	HasCSV bool
	// Error is the name of the expected error (<name>.error), "" for none.
	Error string
}

// The extensions of the files of a test.
const (
	extCSV    = ".csv"
	extJSONL  = ".jsonl"
	extSQL    = ".sql"
	extError  = ".error"
	extParams = ".params"
)

// moduleTests are the tests of a module.
type moduleTests struct {
	contracts []contract
	scenarios []scenario
}

// loadTests reads tests/ of a module. Files outside the layout are left to rule
// test_layout. A missing directory means no tests.
func loadTests(fsys fs.FS, moduleDir string, consumers []project.Consumer) (*moduleTests, error) {
	dir := path.Join(moduleDir, project.TestsDir)
	contracts, err := loadContracts(fsys, path.Join(dir, project.ContractsDir))
	if err != nil {
		return nil, err
	}
	for _, c := range consumers {
		cs, err := loadConsumer(fsys, c)
		if err != nil {
			return nil, fmt.Errorf("consumer %s: %w", c.Name, err)
		}
		contracts = append(contracts, cs...)
	}
	scenarios, err := loadScenarios(fsys, path.Join(dir, project.ScenariosDir))
	if err != nil {
		return nil, err
	}

	return &moduleTests{contracts: contracts, scenarios: scenarios}, nil
}

// loadContracts reads tests/contracts/<object>.csv (CSVWithNames: the header name,type,
// then a column per row) and <object>.sql.
func loadContracts(fsys fs.FS, dir string) ([]contract, error) {
	paths, err := fs.Glob(fsys, path.Join(dir, "*"+extCSV))
	if err != nil {
		return nil, err
	}
	out := make([]contract, 0, len(paths))
	for _, p := range paths {
		c, err := loadContract(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("contract %s: %w", c.Object, err)
		}
		out = append(out, c)
	}

	return out, nil
}

func loadContract(fsys fs.FS, p string) (contract, error) {
	c := contract{Object: strings.TrimSuffix(path.Base(p), extCSV)}
	c.Case = "contract/" + c.Object
	rows, err := readPairs(fsys, p, "type")
	if err != nil {
		return c, err
	}
	c.HasColumns = true
	for _, row := range rows {
		c.Columns = append(c.Columns, column{Name: row[0], Type: row[1]})
	}
	q := strings.TrimSuffix(p, extCSV) + extSQL
	data, err := fs.ReadFile(fsys, q)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return c, nil
	case err != nil:
		return c, err
	}
	c.Query, err = oneQuery(q, string(data))

	return c, err
}

// readPairs reads a CSV file of two columns with the header name,<second>: its rows
// after the header.
func readPairs(fsys fs.FS, p, second string) ([][]string, error) {
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return nil, err
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = 2
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInvalidTest, p, err)
	}
	if len(rows) == 0 || rows[0][0] != "name" || rows[0][1] != second {
		return nil, fmt.Errorf("%w: %s: the first line must be the header name,%s", ErrInvalidTest, p, second)
	}

	return rows[1:], nil
}

// loadConsumer reads the queries of the folder of a consumer: <name>.sql with its
// optional <name>.csv (the columns) and <name>.params (the values of its parameters).
// A folder that cannot be read is one failing case.
func loadConsumer(fsys fs.FS, c project.Consumer) ([]contract, error) {
	if c.Problem != "" {
		return []contract{{Case: "contract/" + c.Name, Consumer: c.Name, Problem: c.Problem}}, nil
	}
	names, err := files(fsys, c.Dir)
	if err != nil {
		return nil, err
	}
	var out []contract
	for _, n := range names {
		if path.Ext(n) != extSQL {
			continue
		}
		base := path.Join(c.Dir, strings.TrimSuffix(n, extSQL))
		k, err := loadConsumerQuery(fsys, c.Name, base)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}

	return out, nil
}

func loadConsumerQuery(fsys fs.FS, consumer, base string) (contract, error) {
	c := contract{Case: "contract/" + consumer + "/" + path.Base(base), Consumer: consumer}
	src, err := fs.ReadFile(fsys, base+extSQL)
	if err != nil {
		return c, err
	}
	if c.Query, err = oneQuery(base+extSQL, string(src)); err != nil {
		return c, err
	}
	rows, err := readPairs(fsys, base+extCSV, "type")
	switch {
	case err == nil:
		c.HasColumns = true
		for _, row := range rows {
			c.Columns = append(c.Columns, column{Name: row[0], Type: row[1]})
		}
	case !errors.Is(err, fs.ErrNotExist):
		return c, err
	}
	rows, err = readPairs(fsys, base+extParams, "value")
	switch {
	case err == nil:
		c.Params = make(map[string]string, len(rows))
		for _, row := range rows {
			c.Params[row[0]] = row[1]
		}
	case !errors.Is(err, fs.ErrNotExist):
		return c, err
	}

	return c, nil
}

// oneQuery returns the only statement of the file p as written: without the comments
// around it and its final `;`, which would end up inside DESCRIBE (…) or before FORMAT.
func oneQuery(p, src string) (string, error) {
	sts := sqlfile.Statements(src)
	if len(sts) != 1 {
		return "", fmt.Errorf("%w: %s must hold one statement, it holds %d", ErrInvalidTest, p, len(sts))
	}
	toks := sts[0].Tokens

	return src[toks[0].Off:toks[len(toks)-1].End], nil
}

// loadScenarios reads every folder of tests/scenarios, in the order of their names.
func loadScenarios(fsys fs.FS, dir string) ([]scenario, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []scenario
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		s, err := loadScenario(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("scenario %s: %w", e.Name(), err)
		}
		s.Case = "scenario/" + s.Name
		out = append(out, s)
	}

	return out, nil
}

// loadScenario reads given/ (its .csv, .jsonl and .sql files), expect/ (its queries with
// their results) and teardown.sql of the scenario in dir.
func loadScenario(fsys fs.FS, dir string) (scenario, error) {
	s := scenario{Name: path.Base(dir), Dir: dir}
	given, err := files(fsys, path.Join(dir, "given"))
	if err != nil {
		return s, err
	}
	for _, name := range given {
		if ext := path.Ext(name); ext == extCSV || ext == extJSONL || ext == extSQL {
			s.Given = append(s.Given, path.Join(dir, "given", name))
		}
	}
	expect, err := files(fsys, path.Join(dir, "expect"))
	if err != nil {
		return s, err
	}
	for _, name := range expect {
		if path.Ext(name) != extSQL {
			continue
		}
		e, err := loadExpectation(fsys, path.Join(dir, "expect", strings.TrimSuffix(name, extSQL)))
		if err != nil {
			return s, err
		}
		s.Expect = append(s.Expect, e)
	}
	if _, err := fs.Stat(fsys, path.Join(dir, "teardown.sql")); err == nil {
		s.Teardown = path.Join(dir, "teardown.sql")
	}

	return s, nil
}

// loadExpectation reads <base>.sql and its result, <base>.csv or <base>.error.
func loadExpectation(fsys fs.FS, base string) (expectation, error) {
	e := expectation{Name: path.Base(base), Path: base + extSQL}
	src, err := fs.ReadFile(fsys, e.Path)
	if err != nil {
		return e, err
	}
	if e.Query, err = oneQuery(e.Path, string(src)); err != nil {
		return e, err
	}
	if e.Error, err = readOptional(fsys, base+extError); err != nil {
		return e, err
	}
	e.Error = strings.TrimSpace(e.Error)
	data, err := fs.ReadFile(fsys, base+extCSV)
	switch {
	case err == nil:
		e.CSV, e.HasCSV = string(data), true
	case !errors.Is(err, fs.ErrNotExist):
		return e, err
	}
	if e.HasCSV && e.Error != "" {
		return e, fmt.Errorf("%w: %s has both a .csv and an .error", ErrInvalidTest, e.Path)
	}

	return e, nil
}

// files returns the names of the files of dir, sorted; none when it does not exist.
func files(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)

	return out, nil
}

// readOptional returns the content of the file p, "" when it does not exist.
func readOptional(fsys fs.FS, p string) (string, error) {
	data, err := fs.ReadFile(fsys, p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	return string(data), err
}

// givenTable returns the table a data file of given/ is loaded into: its name after the
// number, without the extension (01_customers.csv: customers).
func givenTable(p string) string {
	name := strings.TrimSuffix(path.Base(p), path.Ext(p))
	if _, rest, ok := strings.Cut(name, "_"); ok {
		return rest
	}

	return name
}
