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

	"gopkg.in/yaml.v3"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// ErrInvalidTest is returned for a contract or scenario file that cannot be used.
var ErrInvalidTest = errcode.New("project_invalid", "invalid test file")

// contract is tests/contracts/<object>.csv with its optional query
// (docs/spec/TESTS_FORMAT.md, "Contracts").
type contract struct {
	Object  string
	Columns []column
	// Query is <object>.sql, the query of a parameterised view; "" for none.
	Query string
}

type column struct {
	Name string
	Type string
}

// scenario is a scenario file (docs/spec/TESTS_FORMAT.md, "Scenarios").
type scenario struct {
	Name          string    `yaml:"name"`
	Setup         []string  `yaml:"setup"`
	Fixtures      []fixture `yaml:"fixtures"`
	AfterFixtures []string  `yaml:"after_fixtures"`
	Checks        []check   `yaml:"checks"`
	Teardown      []string  `yaml:"teardown"`

	dir string // directory of the file in the fs.FS
}

type fixture struct {
	Name  string `yaml:"name"`
	Table string `yaml:"table"`
	File  string `yaml:"file"`
}

type check struct {
	Name             string     `yaml:"name"`
	Query            string     `yaml:"query"`
	QueryFile        string     `yaml:"query_file"`
	Expected         string     `yaml:"expected"`
	ExpectedRows     [][]string `yaml:"expected_rows"`
	ExpectedRowsFile string     `yaml:"expected_rows_file"`
	ExpectedJSONFile string     `yaml:"expected_json_file"`
}

func (c *check) validate() error {
	switch {
	case strings.TrimSpace(c.Name) == "":
		return fmt.Errorf("%w: check name is required", ErrInvalidTest)
	case strings.TrimSpace(c.Query) == "" && strings.TrimSpace(c.QueryFile) == "":
		return fmt.Errorf("%w: check %q: query or query_file is required", ErrInvalidTest, c.Name)
	case strings.TrimSpace(c.ExpectedJSONFile) != "" &&
		(len(c.ExpectedRows) > 0 || strings.TrimSpace(c.ExpectedRowsFile) != ""):
		return fmt.Errorf("%w: check %q: expected_json_file and expected_rows / expected_rows_file are "+
			"mutually exclusive", ErrInvalidTest, c.Name)
	}

	return nil
}

// moduleTests are the tests of a module.
type moduleTests struct {
	contracts []contract
	scenarios []scenario
}

// loadTests reads tests/ of a module: contracts from tests/contracts (not recursive),
// scenarios from every other *.yaml / *.yml under tests/, in sorted path order. A
// missing directory means no tests.
func loadTests(fsys fs.FS, moduleDir string) (*moduleTests, error) {
	dir := path.Join(moduleDir, "tests")
	scenarios, err := loadScenarios(fsys, dir)
	if err != nil {
		return nil, err
	}
	contracts, err := loadContracts(fsys, path.Join(dir, "contracts"))
	if err != nil {
		return nil, err
	}

	return &moduleTests{contracts: contracts, scenarios: scenarios}, nil
}

func loadScenarios(fsys fs.FS, dir string) ([]scenario, error) {
	var paths []string
	err := fs.WalkDir(fsys, dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p == path.Join(dir, "contracts"):
			return fs.SkipDir
		case !d.IsDir() && isYAML(p):
			paths = append(paths, p)
		}

		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	slices.Sort(paths)
	out := make([]scenario, 0, len(paths))
	for _, p := range paths {
		var s scenario
		if err := decode(fsys, p, &s); err != nil {
			return nil, err
		}
		if s.Name == "" {
			s.Name = path.Base(p)
		}
		s.dir = path.Dir(p)
		if err := s.validate(); err != nil {
			return nil, fmt.Errorf("scenario %q (%s): %w", s.Name, p, err)
		}
		out = append(out, s)
	}

	return out, nil
}

func (s *scenario) validate() error {
	for i := range s.Checks {
		if err := s.Checks[i].validate(); err != nil {
			return err
		}
	}
	for _, f := range s.Fixtures {
		if strings.TrimSpace(f.Table) == "" || strings.TrimSpace(f.File) == "" {
			return fmt.Errorf("%w: fixture %q: table and file are required", ErrInvalidTest, f.Name)
		}
	}

	return nil
}

// loadContracts reads tests/contracts/<object>.csv (CSVWithNames: the header name,type,
// then a column per row) and <object>.sql. Other files are left to rule test_layout.
func loadContracts(fsys fs.FS, dir string) ([]contract, error) {
	paths, err := fs.Glob(fsys, path.Join(dir, "*.csv"))
	if err != nil {
		return nil, err
	}
	out := make([]contract, 0, len(paths))
	for _, p := range paths {
		c, err := loadContract(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("contract %s: %w", p, err)
		}
		out = append(out, c)
	}

	return out, nil
}

func loadContract(fsys fs.FS, p string) (contract, error) {
	c := contract{Object: strings.TrimSuffix(path.Base(p), ".csv")}
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return c, err
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = 2
	rows, err := r.ReadAll()
	if err != nil {
		return c, fmt.Errorf("%w: %w", ErrInvalidTest, err)
	}
	if len(rows) == 0 || rows[0][0] != "name" || rows[0][1] != "type" {
		return c, fmt.Errorf("%w: the first line must be the header name,type", ErrInvalidTest)
	}
	for _, row := range rows[1:] {
		c.Columns = append(c.Columns, column{Name: row[0], Type: row[1]})
	}
	q, err := fs.ReadFile(fsys, strings.TrimSuffix(p, ".csv")+".sql")
	switch {
	case err == nil:
		c.Query = strings.TrimRight(strings.TrimSpace(string(q)), ";")
	case !errors.Is(err, fs.ErrNotExist):
		return c, err
	}

	return c, nil
}

func isYAML(p string) bool {
	ext := strings.ToLower(path.Ext(p))

	return ext == ".yaml" || ext == ".yml"
}

func decode(fsys fs.FS, p string, v any) error {
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: parse %s: %w", ErrInvalidTest, p, err)
	}

	return nil
}

// readRelative reads a file referenced by a scenario, relative to its directory, and
// checks its extension.
func readRelative(fsys fs.FS, dir, file, ext string) ([]byte, error) {
	p := path.Join(dir, file)
	if ext != "" && !strings.EqualFold(path.Ext(p), ext) {
		return nil, fmt.Errorf("%w: only %s is supported, got %s", ErrInvalidTest, ext, p)
	}

	return fs.ReadFile(fsys, p)
}
