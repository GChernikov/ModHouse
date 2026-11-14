package modhouse_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/gchernikov/modhouse"

// importRule lists imports forbidden for the non-test files of a package
// (docs/DESIGN.md, "Dependency boundaries"). Paths are relative to the module root; a
// forbidden package includes its subpackages.
type importRule struct {
	pkg    string
	forbid []string
}

var dbDrivers = []string{"database/sql", "github.com/ClickHouse/clickhouse-go/v2", "github.com/ClickHouse/ch-go"}

func modulePkgs(names ...string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, modulePath+"/"+n)
	}

	return out
}

func importRules() []importRule {
	noDB := append(modulePkgs("internal/ddl", "internal/state", "internal/runner", "internal/testenv", "internal/server"),
		dbDrivers...)
	internal := modulePkgs("internal")
	// The packages that compose the others: the engine, the checks, the config and the CLI.
	upper := modulePkgs("internal/engine", "internal/modtest", "internal/check", "internal/config", "internal/cli")

	return []importRule{
		{pkg: "internal/chsql", forbid: internal},
		// The runner of the library CI drives go test and docker; it knows no modhouse code.
		{pkg: "internal/ci", forbid: append(internal, dbDrivers...)},
		{pkg: "internal/project", forbid: append(internal, dbDrivers...)},
		{pkg: "internal/loader", forbid: append(upper, noDB...)},
		{pkg: "internal/graph", forbid: append(upper, noDB...)},
		{pkg: "internal/envsub", forbid: append(upper, noDB...)},
		{pkg: "internal/sqlfile", forbid: append(upper, noDB...)},
		{pkg: "internal/rules", forbid: append(append(upper, modulePkgs("internal/loader")...), noDB...)},
		{pkg: "internal/server", forbid: append(upper, modulePkgs("internal/state", "internal/runner", "internal/ddl")...)},
		{pkg: "internal/ddl", forbid: append(upper, modulePkgs("internal/state", "internal/runner", "internal/rules")...)},
		{pkg: "internal/testenv", forbid: append(upper, modulePkgs("internal/state", "internal/runner")...)},
		{pkg: "internal/state", forbid: upper},
		{pkg: "internal/runner", forbid: upper},
		{pkg: "internal/engine", forbid: modulePkgs("internal/modtest", "internal/check", "internal/config",
			"internal/cli", "internal/testenv", "internal/gitref")},
		{pkg: "internal/modtest", forbid: modulePkgs("internal/state", "internal/runner", "internal/check",
			"internal/config", "internal/cli")},
		{pkg: "internal/check", forbid: modulePkgs("internal/state", "internal/runner", "internal/config", "internal/cli")},
		{pkg: "internal/config", forbid: modulePkgs("internal/modtest", "internal/check", "internal/cli")},
		{pkg: "cmd/modhouse", forbid: append(slices.DeleteFunc(slices.Clone(upper), func(p string) bool {
			return p == modulePath+"/internal/cli"
		}), dbDrivers...)},
	}
}

func TestImportRules(t *testing.T) {
	rules := make(map[string][]string)
	for _, r := range importRules() {
		rules[r.pkg] = r.forbid
	}

	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "examples") {
				return filepath.SkipDir
			}

			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		forbid, ok := rules[filepath.ToSlash(filepath.Dir(path))]
		if !ok {
			return nil
		}

		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			for _, bad := range forbid {
				if p == bad || strings.HasPrefix(p, bad+"/") {
					t.Errorf("%s imports %s, forbidden by the dependency boundaries in docs/DESIGN.md", path, p)
				}
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
