package modhouse_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// errorFiles are the non-test files of the packages of the binary, by package directory.
func errorFiles(t *testing.T) map[string][]*ast.File {
	t.Helper()
	out := make(map[string][]*ast.File)
	fset := token.NewFileSet()
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path == filepath.Join("internal", "ci") || path == filepath.Join("internal", "chtest")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		out[filepath.Dir(path)] = append(out[filepath.Dir(path)], f)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// TestErrorCodes: every error of the binary has a code of the registry of errcode, so a
// program tells the causes apart by the code alone (docs/spec/OUTPUT.md, "Error codes"). An
// error type has a method Code, or Unwrap (a wrapper passes the code of its cause); a
// sentinel is made by errcode.New, not errors.New; every code is in the registry, every
// code of the registry is used, and the table of the spec lists exactly the registry.
func TestErrorCodes(t *testing.T) {
	used, warned, literals := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for dir, files := range errorFiles(t) {
		consts := make(map[string]string)
		methods := make(map[string]map[string]bool) // type → methods
		for _, f := range files {
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.GenDecl:
					checkSentinels(t, dir, d, consts)
				case *ast.FuncDecl:
					if d.Recv != nil {
						typ := receiverType(d)
						if methods[typ] == nil {
							methods[typ] = make(map[string]bool)
						}
						methods[typ][d.Name.Name] = true
					}
				}
			}
		}
		for _, f := range files {
			collectCodes(f, consts, used, warned)
			collectLiterals(f, literals)
		}
		for typ, m := range methods {
			if m["Error"] && !m["Code"] && !m["Unwrap"] {
				t.Errorf("%s: error type %s has no method Code (errcode)", dir, typ)
			}
		}
	}
	registry := errcode.Codes()
	for c := range used {
		if !slices.Contains(registry, c) {
			t.Errorf("code %q is not in the registry of errcode", c)
		}
	}
	for _, c := range registry {
		if !used[c] {
			t.Errorf("code %q of the registry is used by no error", c)
		}
	}
	if spec := specCodes(t, "Error codes"); !slices.Equal(spec, registry) {
		t.Errorf("the table of codes in docs/spec/OUTPUT.md:\n%v\nthe registry:\n%v", spec, registry)
	}
	// A warning of the log goes through errcode.Warning; one of a result is a literal of
	// its projection (cli).
	warnings := errcode.WarningCodes()
	for c := range warned {
		if !slices.Contains(warnings, c) {
			t.Errorf("warning code %q is not in the registry of errcode", c)
		}
	}
	for _, c := range warnings {
		if !warned[c] && !literals[c] {
			t.Errorf("warning code %q of the registry is used nowhere", c)
		}
	}
	if spec := specCodes(t, "Warning codes"); !slices.Equal(spec, warnings) {
		t.Errorf("the table of warning codes in docs/spec/OUTPUT.md:\n%v\nthe registry:\n%v", spec, warnings)
	}
}

// checkSentinels refuses a package-level errors.New (outside errcode) and records the
// string constants.
func checkSentinels(t *testing.T, dir string, d *ast.GenDecl, consts map[string]string) {
	t.Helper()
	for _, spec := range d.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, v := range vs.Values {
			if lit, ok := v.(*ast.BasicLit); ok && d.Tok == token.CONST && lit.Kind == token.STRING {
				consts[vs.Names[i].Name], _ = strconv.Unquote(lit.Value)
			}
			if d.Tok == token.VAR && callOf(v, "errors", "New") != nil && dir != filepath.Join("internal", "errcode") {
				t.Errorf("%s: %s = errors.New: a sentinel error is made by errcode.New", dir, vs.Names[i].Name)
			}
		}
	}
}

// collectCodes adds the codes f gives errors (the first argument of errcode.New and
// errcode.Wrap, what methods Code and server.CodeOf return) to used and the codes of
// errcode.Warning to warned.
func collectCodes(f *ast.File, consts map[string]string, used, warned map[string]bool) {
	add := func(set map[string]bool, e ast.Expr) {
		switch v := e.(type) {
		case *ast.BasicLit:
			if s, err := strconv.Unquote(v.Value); err == nil && v.Kind == token.STRING && s != "" {
				set[s] = true
			}
		case *ast.Ident:
			if s, ok := consts[v.Name]; ok {
				set[s] = true
			}
		}
	}
	value := func(e ast.Expr) { add(used, e) }
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if c := callOf(x, "errcode", "New"); c != nil {
				value(c.Args[0])
			} else if c := callOf(x, "errcode", "Wrap"); c != nil {
				value(c.Args[0])
			} else if c := callOf(x, "errcode", "Warning"); c != nil {
				add(warned, c.Args[2])
			}
		case *ast.FuncDecl:
			if x.Name.Name == "Code" || x.Name.Name == "CodeOf" {
				ast.Inspect(x.Body, func(n ast.Node) bool {
					if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
						value(r.Results[0])
					}

					return true
				})
			}
		}

		return true
	})
}

// collectLiterals adds the string literals of f.
func collectLiterals(f *ast.File, literals map[string]bool) {
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil {
				literals[s] = true
			}
		}

		return true
	})
}

// callOf returns e when it is a call of pkg.name.
func callOf(e ast.Expr, pkg, name string) *ast.CallExpr {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return nil
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != pkg {
		return nil
	}

	return call
}

func receiverType(d *ast.FuncDecl) string {
	t := d.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}

	return ""
}

// specCodes are the codes of the table of a section of docs/spec/OUTPUT.md.
func specCodes(t *testing.T, title string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("docs", "spec", "OUTPUT.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(data), "\n### "+title+"\n")
	if !ok {
		t.Fatalf("docs/spec/OUTPUT.md has no section ### %s", title)
	}
	section, _, _ = strings.Cut(section, "\n#")
	codes := make(map[string]bool)
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\|").FindAllStringSubmatch(section, -1) {
		codes[m[1]] = true
	}

	return slices.Sorted(maps.Keys(codes))
}
