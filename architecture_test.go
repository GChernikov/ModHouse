package modhouse_test

import (
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/gchernikov/modhouse"

var update = flag.Bool("update", false, "rewrite the diagram of the layers in docs/DESIGN.md")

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

// outside are the imports that reach outside the process or own the command line, and
// the only packages whose non-test files may import each: the engine knows no git, only
// the scenarios speak HTTP, only the CLI is cobra, only the entry point takes signals
// (docs/DESIGN.md, "Dependency boundaries"). The CI command, outside the binary, drives
// go test and docker compose.
var outside = map[string][]string{
	"os/exec":                {"internal/gitref", "internal/ci"},
	"net/http":               {"internal/modtest", "internal/ci"},
	"github.com/spf13/cobra": {"internal/cli"},
	"os/signal":              {"cmd/modhouse", "internal/ci"},
}

// layers are the layers of the module, each after the ones it imports. Two stacks meet
// in the engine: the project (text, model, rules), read from files, and the server
// (driver, catalog, store), read and written through a connection; neither knows the
// other.
var layers = []layer{
	// The codes of errors: what a program that runs modhouse tells the causes apart by.
	{name: "errors", pkgs: []string{"internal/errcode"}},
	// The kinds of objects: the vocabulary of both stacks.
	{name: "kind", pkgs: []string{"internal/kind"}},

	// The local ClickHouse parser: embedded WASM, no server or project dependencies.
	{name: "parser", pkgs: []string{"internal/chast"}},

	// The text of SQL: placeholders, lexer, statements, normalisation, object names.
	{
		name: "text", pkgs: []string{"internal/envsub", "internal/sqlfile"}, imports: []string{"errors", "kind", "parser"},
		within: [][2]string{{"internal/sqlfile", "internal/envsub"}},
	},
	// The model of a project and its graph: modules, files, schema.lock, policies,
	// layers. Owned here, not by whoever reads it from disk.
	{
		name: "project", pkgs: []string{"internal/project", "internal/graph"}, imports: []string{"errors", "kind"},
		within: [][2]string{{"internal/graph", "internal/project"}},
	},
	// The project read from an fs.FS.
	{name: "loader", pkgs: []string{"internal/loader"}, imports: []string{"errors", "text", "project"}},
	// The rules of lint: on the model, not on the files.
	{name: "rules", pkgs: []string{"internal/rules"}, imports: []string{"kind", "text", "project"}},

	// The database driver and what ClickHouse tells through it (error codes).
	{name: "driver", pkgs: []string{"internal/chsql"}, db: true},
	// What the server knows: its facts, its catalog of objects and references. No project:
	// the model of the server is apart from the lock format.
	{
		name: "catalog", pkgs: []string{"internal/server", "internal/ddl"},
		imports: []string{"errors", "kind", "text", "driver", "parser"}, db: true,
	},
	// modhouse's own tables: the journal, the lock, the runner that records migrations.
	{
		name: "store", pkgs: []string{"internal/state", "internal/runner"},
		imports: []string{"errors", "text", "driver"}, db: true, within: [][2]string{{"internal/runner", "internal/state"}},
	},
	// Scratch databases, given to the engine by its caller.
	{name: "scratch", pkgs: []string{"internal/testenv"}, imports: []string{"errors", "text"}, db: true},

	// The engine: plan, install, adopt, refresh. Git-agnostic, no scratch databases of its
	// own.
	{
		name: "engine", pkgs: []string{"internal/engine"},
		imports: []string{"errors", "kind", "text", "project", "loader", "rules", "driver", "catalog", "store"},
		db:      true,
	},
	// The checks of a database: they work on a schema created by any migrator, so never
	// through modhouse's own tables.
	{
		name: "checks", pkgs: []string{"internal/modtest", "internal/check"},
		imports: []string{"errors", "kind", "text", "project", "driver", "catalog", "engine"}, db: true,
		within: [][2]string{{"internal/check", "internal/modtest"}},
	},
	// modhouse.yaml → options of the engine and the scratch databases.
	{
		name: "config", pkgs: []string{"internal/config"},
		imports: []string{"errors", "kind", "text", "project", "rules", "driver", "engine", "scratch"}, db: true,
	},
	// Git refs as file systems: the CLI only.
	{name: "git", pkgs: []string{"internal/gitref"}, imports: []string{"errors"}},
	// The CLI composes everything of the binary.
	{
		name: "cli", pkgs: []string{"internal/cli"},
		imports: []string{
			"errors", "kind", "text", "project", "loader", "rules", "driver", "catalog", "store", "scratch",
			"engine", "checks", "config", "git",
		},
		db: true,
	},
	{name: "cmd", pkgs: []string{"cmd/modhouse"}, imports: []string{"cli"}},

	// Not in the binary: the helpers of the integration and e2e tests (the e2e tests of the
	// examples too), and the command of the library CI (it drives go test and docker
	// compose, it knows no modhouse code).
	{name: "testing", pkgs: []string{"internal/chtest", "e2e", "examples"}, imports: []string{"text", "scratch"}, db: true},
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
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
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
			if only, ok := outside[p]; ok && !slices.Contains(only, pkg) {
				t.Errorf("%s imports %s, which only %s may import (docs/DESIGN.md, \"Dependency boundaries\")",
					path, p, strings.Join(only, ", "))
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

// The diagram of the layers in docs/DESIGN.md sits between these lines.
const (
	diagramDoc   = "docs/DESIGN.md"
	diagramBegin = "<!-- layers: generated by architecture_test.go, go test -update . -->"
	diagramEnd   = "<!-- /layers -->"
)

// diagram draws the layers as a Mermaid flowchart, lower layers at the bottom; an arrow
// is "imports". An import that follows from others (engine → kind through text) is not
// drawn: the table of docs/DESIGN.md lists them all.
func diagram() string {
	byName := make(map[string]layer)
	for _, l := range layers {
		byName[l.name] = l
	}
	// reaches reports whether layer from imports to through other layers (not only
	// directly when direct is set).
	var reaches func(from, to string, direct bool) bool
	reaches = func(from, to string, direct bool) bool {
		for _, n := range byName[from].imports {
			if (n == to && !direct) || reaches(n, to, false) {
				return true
			}
		}

		return false
	}
	var b strings.Builder
	b.WriteString("```mermaid\nflowchart BT\n")
	for _, l := range layers {
		pkgs := make([]string, len(l.pkgs))
		for i, p := range l.pkgs {
			pkgs[i] = strings.TrimPrefix(p, "internal/")
		}
		label := l.name
		if len(pkgs) > 1 || pkgs[0] != l.name {
			label += ": " + strings.Join(pkgs, ", ")
		}
		fmt.Fprintf(&b, "  %s[\"%s\"]\n", l.name, label)
	}
	for _, l := range layers {
		for _, to := range l.imports {
			if !reaches(l.name, to, true) {
				fmt.Fprintf(&b, "  %s --> %s\n", l.name, to)
			}
		}
	}
	b.WriteString("```")

	return b.String()
}

// TestLayersDiagram: the diagram of docs/DESIGN.md is the one of the layers above
// (go test -update . rewrites it).
func TestLayersDiagram(t *testing.T) {
	doc, err := os.ReadFile(diagramDoc)
	if err != nil {
		t.Fatal(err)
	}
	before, rest, ok := strings.Cut(string(doc), diagramBegin+"\n")
	_, after, ok2 := strings.Cut(rest, diagramEnd)
	if !ok || !ok2 {
		t.Fatalf("%s has no %s … %s", diagramDoc, diagramBegin, diagramEnd)
	}
	want := before + diagramBegin + "\n" + diagram() + "\n" + diagramEnd + after
	if want == string(doc) {
		return
	}
	if *update {
		if err := os.WriteFile(diagramDoc, []byte(want), 0o600); err != nil {
			t.Fatal(err)
		}

		return
	}
	t.Errorf("the diagram of the layers in %s is stale: go test -update .", diagramDoc)
}
