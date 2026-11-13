package modhouse_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/gchernikov/modhouse"

// importRule lists imports forbidden for the non-test files of a package
// (docs/DESIGN.md, "Dependency boundaries"). Paths are relative to the module root;
// "." is the root package.
type importRule struct {
	pkg    string
	forbid []string
}

var dbDrivers = []string{"database/sql", "github.com/ClickHouse/clickhouse-go/v2", "github.com/ClickHouse/ch-go"}

func modulePkgs(names ...string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if n == "." {
			out = append(out, modulePath)

			continue
		}
		out = append(out, modulePath+"/"+n)
	}

	return out
}

func importRules() []importRule {
	noDB := append(modulePkgs("internal/ddl", "internal/state", "internal/runner", "internal/testenv", "internal/server"),
		dbDrivers...)

	internal := modulePkgs("internal")

	return []importRule{
		{pkg: "internal/chsql", forbid: append(modulePkgs("."), internal...)},
		{pkg: "internal/project", forbid: append(modulePkgs("."), append(internal, dbDrivers...)...)},
		{pkg: "internal/loader", forbid: noDB},
		{pkg: "internal/graph", forbid: noDB},
		{pkg: "internal/envsub", forbid: noDB},
		{pkg: "internal/sqlfile", forbid: noDB},
		{pkg: "internal/rules", forbid: append(modulePkgs(".", "internal/loader"), noDB...)},
		{pkg: "internal/server", forbid: modulePkgs(".", "internal/state", "internal/runner", "internal/ddl", "cli")},
		{pkg: "internal/ddl", forbid: modulePkgs(".", "internal/state", "internal/runner", "internal/rules", "cli")},
		{pkg: "internal/testenv", forbid: modulePkgs("internal/state", "internal/runner", "cli")},
		{pkg: "internal/state", forbid: modulePkgs("cli", "modhousetest")},
		{pkg: "internal/runner", forbid: modulePkgs("cli", "modhousetest")},
		{pkg: "modhousetest", forbid: modulePkgs("internal/state", "internal/runner", "cli")},
		{pkg: ".", forbid: modulePkgs("cli", "config", "modhousetest", "internal/testenv", "internal/gitref")},
		{pkg: "config", forbid: modulePkgs("cli", "modhousetest")},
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
				// The root package is matched exactly; others include their subpackages.
				if p == bad || (bad != modulePath && strings.HasPrefix(p, bad+"/")) {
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
