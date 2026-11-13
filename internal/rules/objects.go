package rules

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
)

// fileObjectName: a schema file creates objects named after the file only.
type fileObjectName struct{}

func (fileObjectName) Name() string { return "file_object_name" }

func (fileObjectName) Check(c *Context) []Violation {
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		creates := c.Creates(sf.File)
		if len(creates) == 0 {
			out = append(out, Violation{
				Module: sf.Module.Name, Path: sf.File.Path,
				Message: fmt.Sprintf("no CREATE statement found: a schema file creates the object of its name (%s)",
					sf.File.Stem()),
			})

			continue
		}
		for _, cr := range creates {
			v := Violation{Module: sf.Module.Name, Path: sf.File.Path, Line: cr.Line}
			switch {
			case cr.Database != "":
				v.Message = fmt.Sprintf("object name %s.%s must be unqualified", cr.Database, cr.Name)
			case project.NotFileName(cr.Name) != "":
				why := project.NotFileName(cr.Name)
				v.Message = fmt.Sprintf("object name %q cannot be a file name: %s", cr.Name, why)
			case cr.Name != sf.File.Stem():
				v.Message = fmt.Sprintf("creates %s, but the file name requires %s", cr.Name, sf.File.Stem())
			default:
				continue
			}
			out = append(out, v)
		}
	}

	return out
}

// modulePrefix: objects of a module with a prefix start with it.
type modulePrefix struct{}

func (modulePrefix) Name() string { return "module_prefix" }

func (modulePrefix) Check(c *Context) []Violation {
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		prefix := sf.Module.Prefix
		if prefix == "" {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			if !strings.HasPrefix(obj.name, prefix) {
				out = append(out, Violation{
					Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line,
					Message: fmt.Sprintf("object %s does not start with the module prefix %q", obj.name, prefix),
				})
			}
		}
	}

	return out
}

type object struct {
	name string
	line int
}

// objectNames returns the objects created by a schema file, or the file stem when the
// file has no recognized CREATE.
func objectNames(c *Context, f *project.File) []object {
	creates := c.Creates(f)
	if len(creates) == 0 {
		return []object{{name: f.Stem()}}
	}
	out := make([]object, len(creates))
	for i, cr := range creates {
		out[i] = object{name: cr.Name, line: cr.Line}
	}

	return out
}

// uniqueObjectNames: an object name is declared once in the project (docs/DESIGN.md,
// "Naming and files"): not by two modules, not by two files of a module, not in a
// spelling that differs only in case (case-insensitive file systems), not as a state
// table of modhouse.
type uniqueObjectNames struct{}

func (uniqueObjectNames) Name() string { return "unique_object_names" }

type decl struct {
	module string
	path   string
	name   string
	line   int
}

func (uniqueObjectNames) Check(c *Context) []Violation {
	byFold := make(map[string][]decl)
	for _, sf := range c.SchemaFiles() {
		for _, obj := range objectNames(c, sf.File) {
			key := strings.ToLower(obj.name)
			byFold[key] = append(byFold[key], decl{sf.Module.Name, sf.File.Path, obj.name, obj.line})
		}
	}
	state := make(map[string]string, len(c.StateTables))
	for _, t := range c.StateTables {
		state[strings.ToLower(t)] = t
	}
	var out []Violation
	for key, decls := range byFold {
		for _, d := range decls {
			v := Violation{Module: d.module, Path: d.path, Line: d.line}
			if t, ok := state[key]; ok {
				v.Message = fmt.Sprintf("object %s is named like the modhouse state table %s", d.name, t)
				out = append(out, v)
			}
			if msg := collision(d, decls); msg != "" {
				v.Message = msg
				out = append(out, v)
			}
		}
	}

	return out
}

// collision says how the other declarations of a name in any case collide with d.
func collision(d decl, decls []decl) string {
	var modules, paths, spellings []string
	for _, o := range decls {
		if o.name != d.name {
			spellings = append(spellings, o.name)

			continue
		}
		modules = append(modules, o.module)
		paths = append(paths, o.path)
	}
	slices.Sort(modules)
	modules = slices.Compact(modules)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	slices.Sort(spellings)
	spellings = slices.Compact(spellings)
	switch {
	case len(modules) > 1:
		return fmt.Sprintf("object %s is declared by modules %s", d.name, strings.Join(modules, ", "))
	case len(paths) > 1:
		return fmt.Sprintf("object %s is declared by files %s", d.name, strings.Join(paths, ", "))
	case len(spellings) > 0:
		return fmt.Sprintf("object %s differs only in case from %s", d.name, strings.Join(spellings, ", "))
	default:
		return ""
	}
}

// naming: object names follow the pattern configured for their kind (naming in
// modhouse.yaml), after the module prefix. Without configured patterns it checks nothing.
type naming struct{}

func (naming) Name() string { return "naming" }

func (naming) Check(c *Context) []Violation {
	if len(c.Naming) == 0 {
		return nil
	}
	var out []Violation
	for _, sf := range c.SchemaFiles() {
		kind, _ := c.Kind(sf)
		pattern, ok := c.Naming[kind]
		if !ok {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			name := strings.TrimPrefix(obj.name, sf.Module.Prefix)
			if ok, _ := path.Match(pattern, name); ok {
				continue
			}
			msg := fmt.Sprintf("%s %s does not match the naming pattern %q", kind, obj.name, pattern)
			if sf.Module.Prefix != "" {
				msg += fmt.Sprintf(" after the module prefix %q", sf.Module.Prefix)
			}
			out = append(out, Violation{Module: sf.Module.Name, Path: sf.File.Path, Line: obj.line, Message: msg})
		}
	}

	return out
}
