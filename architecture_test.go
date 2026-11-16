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

// layer is a group of packages of the module (docs/DESIGN.md, "Dependency
// boundaries"). The non-test files of a package import packages of the layers named in
// imports, of its own layer only along an edge of within, and a database driver only
// when db is set. Every package of the module belongs to one layer.
type layer struct {
	name    string
	pkgs    []string    // paths relative to the module root
	imports []string    // names of the layers below it
	within  [][2]string // {from, to}: the imports inside the layer
	db      bool
}

var dbDrivers = []string{"database/sql", "github.com/ClickHouse/clickhouse-go/v2", "github.com/ClickHouse/ch-go"}

// layers are the layers of the module, each after the ones it imports. Two stacks meet
// in the engine: the project (text, model, rules), read from files, and the server
// (driver, catalog, store), read and written through a connection; neither knows the
// other.
var layers = []layer{
	// The kinds of objects: the vocabulary of both stacks.
	{name: "kind", pkgs: []string{"internal/kind"}},

	// The text of SQL: placeholders, lexer, statements, normalisation, object names.
	{
		name: "text", pkgs: []string{"internal/envsub", "internal/sqlfile"}, imports: []string{"kind"},
		within: [][2]string{{"internal/sqlfile", "internal/envsub"}},
	},
	// The model of a project and its graph: modules, files, schema.lock, policies,
	// layers. Owned here, not by whoever reads it from disk.
	{
		name: "project", pkgs: []string{"internal/project", "internal/graph"}, imports: []string{"kind"},
		within: [][2]string{{"internal/graph", "internal/project"}},
	},
	// The project read from an fs.FS.
	{name: "loader", pkgs: []string{"internal/loader"}, imports: []string{"text", "project"}},
	// The rules of validate: on the model, not on the files.
	{name: "rules", pkgs: []string{"internal/rules"}, imports: []string{"kind", "text", "project"}},

	// The database driver and what ClickHouse tells through it (error codes).
	{name: "driver", pkgs: []string{"internal/chsql"}, db: true},
	// What the server knows: its facts, its catalog of objects and references. No project:
	// the model of the server is apart from the lock format.
	{
		name: "catalog", pkgs: []string{"internal/server", "internal/ddl"},
		imports: []string{"kind", "text", "driver"}, db: true,
	},
	// modhouse's own tables: the journal, the lock, the runner that records migrations.
	{
		name: "store", pkgs: []string{"internal/state", "internal/runner"}, imports: []string{"text", "driver"},
		db: true, within: [][2]string{{"internal/runner", "internal/state"}},
	},
	// Scratch databases, given to the engine by its caller.
	{name: "scratch", pkgs: []string{"internal/testenv"}, imports: []string{"text"}, db: true},

	// The engine: plan, install, adopt, refresh. Git-agnostic, no scratch databases of its
	// own.
	{
		name: "engine", pkgs: []string{"internal/engine"},
		imports: []string{"kind", "text", "project", "loader", "rules", "driver", "catalog", "store"}, db: true,
	},
	// The checks of a database: they work on a schema created by any migrator, so never
	// through modhouse's own tables.
	{
		name: "checks", pkgs: []string{"internal/modtest", "internal/check"},
		imports: []string{"kind", "text", "project", "driver", "catalog", "engine"}, db: true,
		within: [][2]string{{"internal/check", "internal/modtest"}},
	},
	// modhouse.yaml → options of the engine and the scratch databases.
	{
		name: "config", pkgs: []string{"internal/config"},
		imports: []string{"kind", "text", "project", "rules", "engine", "scratch"}, db: true,
	},
	// Git refs as file systems: the CLI only.
	{name: "git", pkgs: []string{"internal/gitref"}},
	// The CLI composes everything of the binary.
	{
		name: "cli", pkgs: []string{"internal/cli"},
		imports: []string{
			"kind", "text", "project", "loader", "rules", "driver", "catalog", "store", "scratch",
			"engine", "checks", "config", "git",
		},
		db: true,
	},
	{name: "cmd", pkgs: []string{"cmd/modhouse"}, imports: []string{"cli"}},

	// Not in the binary: the helpers of the integration and e2e tests, and the command of
	// the library CI (it drives go test and docker compose, it knows no modhouse code).
	{name: "testing", pkgs: []string{"internal/chtest", "e2e"}, imports: []string{"text", "scratch"}, db: true},
	{name: "ci", pkgs: []string{"internal/ci"}},
}

// allowed returns the packages of the module a package of l may import.
func (l layer) allowed(pkg string, byName map[string]layer) map[string]bool {
	out := make(map[string]bool)
	for _, name := range l.imports {
		for _, p := range byName[name].pkgs {
			out[p] = true
		}
	}
	for _, e := range l.within {
		if e[0] == pkg {
			out[e[1]] = true
		}
	}

	return out
}

func TestLayers(t *testing.T) {
	byName := make(map[string]layer)
	byPkg := make(map[string]layer)
	for _, l := range layers {
		byName[l.name] = l
		for _, p := range l.pkgs {
			if _, ok := byPkg[p]; ok {
				t.Fatalf("%s is in two layers", p)
			}
			byPkg[p] = l
		}
	}
	for _, l := range layers {
		for _, name := range l.imports {
			if _, ok := byName[name]; !ok {
				t.Fatalf("layer %s imports unknown layer %s", l.name, name)
			}
		}
	}

	seen := make(map[string]bool)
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
		pkg := filepath.ToSlash(filepath.Dir(path))
		l, ok := byPkg[pkg]
		if !ok {
			t.Errorf("%s: package %s is in no layer: add it to one (architecture_test.go, docs/DESIGN.md)", path, pkg)

			return nil
		}
		seen[pkg] = true
		allowed := l.allowed(pkg, byName)
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if rel, ok := strings.CutPrefix(p, modulePath+"/"); ok && !allowed[rel] {
				t.Errorf("%s (layer %s) imports %s, outside the layers it may import (docs/DESIGN.md, "+
					"\"Dependency boundaries\")", path, l.name, rel)
			}
			if !l.db && slices.Contains(dbDrivers, p) {
				t.Errorf("%s (layer %s) imports the database driver %s", path, l.name, p)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for p := range byPkg {
		if !seen[p] {
			t.Errorf("layer %s lists %s, which has no Go files", byPkg[p].name, p)
		}
	}
}
