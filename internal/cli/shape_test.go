package cli

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/modtest"
)

var update = flag.Bool("update", false, "rewrite testdata/document.golden")

// results are the types of the result of each command (the result field of its JSON
// document).
var results = map[string]any{
	"version":           versionResult{},
	"lint":              engine.ValidationReport{},
	"plan":              engine.Plan{},
	"install":           engine.Plan{},
	"adopt":             engine.Plan{},
	"rollback":          engine.RollbackPlan{},
	"reapply":           engine.ReapplyPlan{},
	"verify":            engine.VerifyReport{},
	"status":            engine.Status{},
	"diff":              engine.DiffReport{},
	"schema dump":       engine.Dump{},
	"schema refresh":    []*engine.Dump{},
	"schema render":     engine.RenderedSchema{},
	"schema install":    engine.SchemaInstall{},
	"test":              modtest.Report{},
	"check":             check.ProjectReport{},
	"check consistency": check.ConsistencyReport{},
}

// TestDocumentShape pins the JSON document of every command (docs/spec/OUTPUT.md,
// "Output"): its paths and their JSON types, from the Go types, in
// testdata/document.golden. A change of it is a change of the format: an addition, or
// format_version incremented. The e2e test TestCommands checks the documents of the
// binary against the same file.
func TestDocumentShape(t *testing.T) {
	root, _ := newRoot()
	var commands []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Runnable() && c != root {
			commands = append(commands, strings.TrimPrefix(c.CommandPath(), "modhouse "))
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
	slices.Sort(commands)
	listed := slices.Sorted(maps.Keys(results))
	if !slices.Equal(commands, listed) {
		t.Fatalf("commands %v, listed in results %v: list the result of every command", commands, listed)
	}

	var b strings.Builder
	b.WriteString("# The JSON document of every command (docs/spec/OUTPUT.md, \"Output\"): a path, its JSON\n" +
		"# type, omitempty when an empty value is left out; [] an item of an array, {} a value of\n" +
		"# an object of any keys. From the Go types: go test ./internal/cli -run TestDocumentShape -update\n")
	section(&b, "document", reflect.TypeFor[document](), "")
	for _, c := range commands {
		section(&b, c, reflect.TypeOf(results[c]), ".result")
	}
	path := filepath.Join("testdata", "document.golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("the JSON format changed: %s differs from the types (go test ./internal/cli -run "+
			"TestDocumentShape -update, and say the change in docs/spec/)\n%s", path, b.String())
	}
}

func section(b *strings.Builder, name string, t reflect.Type, prefix string) {
	fmt.Fprintf(b, "\n[%s]\n", name)
	if prefix != "" {
		fmt.Fprintf(b, "%s %s\n", prefix, jsonType(t))
	}
	shape(b, t, prefix, nil)
}

// shape writes the paths under t, a value at path.
func shape(b *strings.Builder, t reflect.Type, path string, stack []reflect.Type) {
	t = deref(t)
	switch t.Kind() { //nolint:exhaustive // the other kinds have nothing under them
	case reflect.Slice, reflect.Array:
		if jsonType(t) == "array" {
			fmt.Fprintf(b, "%s[] %s\n", path, jsonType(t.Elem()))
			shape(b, t.Elem(), path+"[]", stack)
		}
	case reflect.Map:
		fmt.Fprintf(b, "%s{} %s\n", path, jsonType(t.Elem()))
		shape(b, t.Elem(), path+"{}", stack)
	case reflect.Struct:
		if t == reflect.TypeFor[time.Time]() {
			return
		}
		if slices.Contains(stack, t) {
			return // recursive: its paths are written above
		}
		fields(b, t, path, append(stack, t))
	}
}

func fields(b *strings.Builder, t reflect.Type, path string, stack []reflect.Type) {
	for f := range t.Fields() {
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && deref(f.Type).Kind() == reflect.Struct {
			fields(b, deref(f.Type), path, stack)

			continue
		}
		if name == "" {
			name = f.Name
		}
		p := path + "." + name
		suffix := ""
		if slices.Contains(strings.Split(opts, ","), "omitempty") {
			suffix = ", omitempty"
		}
		fmt.Fprintf(b, "%s %s%s\n", p, jsonType(f.Type), suffix)
		shape(b, f.Type, p, stack)
	}
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	return t
}

// jsonType is the JSON type a value of t encodes to.
func jsonType(t reflect.Type) string {
	t = deref(t)
	switch {
	case t == reflect.TypeFor[time.Time]():
		return "string"
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return "string"
	}
	switch t.Kind() { //nolint:exhaustive // no other kind is in a document
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8,
		reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	case reflect.Interface:
		return "any"
	default:
		panic("no JSON type for " + t.String())
	}
}
