package engine

import (
	"context"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
)

// PortableDump is what a portable dump (Portable) wrote and found (docs/spec/CLI.md,
// "schema dump"): the variables it wrote at the places that name the environment, the
// dependencies of the environment the objects name, and the objects whose engine or
// source it does not know.
type PortableDump struct {
	Variables    []Variable       `json:"variables"`
	Dependencies []ddl.Dependency `json:"dependencies"`
	Unclassified []Unclassified   `json:"unclassified"`
	used         map[string]bool
	dbVar        string   // the database variable, which the dump writes itself
	hidden       []string // objects whose file would still hold '[HIDDEN]'
}

// HiddenValueError is returned by a portable dump (Portable) when the file of an object
// would hold a value the server hides at no place the dump makes a variable (an argument
// of a parameterised view, 26.11+): installed, it would store '[HIDDEN]'. Nothing is
// written.
type HiddenValueError struct {
	Objects []string
}

func (e *HiddenValueError) Error() string {
	return "the server hides a value of these objects at no place the dump makes a variable, and the file would " +
		"hold '[HIDDEN]': " + strings.Join(e.Objects, ", ") + "; write their SQL by hand (the argument of a " +
		"parameterised view: its value)"
}

// Code is the code of the error (errcode).
func (*HiddenValueError) Code() string { return "dump_refused" }

// Variable is a placeholder a portable dump wrote at a place of an object: Value is what
// the dumped database has there; Required, the server hides it and an operator gives it.
type Variable struct {
	Name     string `json:"name"`
	Object   string `json:"object"`
	Place    string `json:"place"`
	Value    string `json:"value,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Unclassified is an object whose engine or dictionary source a portable dump does not
// know: it may name the environment in places the dump left as they are.
type Unclassified struct {
	Object string `json:"object"`
	Engine string `json:"engine"`
}

// liveFile returns the file and the lock entry of an object of a live database: as the
// transforms give them, the places that name the environment as variables in a portable
// dump.
func (d *Dump) liveFile(ctx context.Context, k *ddl.Canonicalizer, t ddl.Table, content, entry string,
) (string, string, error) {
	if d.Portable == nil {
		return content, entry, nil
	}

	return d.Portable.take(ctx, k, t, content, entry)
}

// take writes the places of the object t that name the environment (ddl.PortableOf) as
// variables into its file content and its lock entry, and records them.
func (p *PortableDump) take(ctx context.Context, k *ddl.Canonicalizer, t ddl.Table, content, entry string,
) (string, string, error) {
	found, err := ddl.PortableOfChecked(t.Name, t.Engine, content, p.dbVar)
	if err != nil { return "", "", err }
	bound := make(map[string]string, len(found.Places))
	for _, pl := range found.Places {
		name := p.name(t.Name, pl.Role)
		bound[pl.Address] = "'${" + name + "}'"
		p.Variables = append(p.Variables, Variable{
			Name: name, Object: t.Name, Place: pl.Address, Value: pl.Value, Required: pl.Required,
		})
	}
	p.Dependencies = append(p.Dependencies, found.Dependencies...)
	if found.Unclassified {
		p.Unclassified = append(p.Unclassified, Unclassified{Object: t.Name, Engine: t.Engine})
	}
	content, err = ddl.Bind(content, bound, false)
	if err != nil {
		return "", "", err
	}
	if hiddenLiteral(content) {
		p.hidden = append(p.hidden, t.Name)
	}
	entry, err = ddl.LockEntry(ctx, k, entry, bound)

	return content, entry, err
}

// name returns the variable of a place of an object: the object and the role of the
// place, upper-cased, every other character an underscore (a variable name is
// [A-Z][A-Z0-9_]*), a suffix _2, _3, … when another place of the dump has the name.
func (p *PortableDump) name(object, role string) string {
	base := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		default:
			return '_'
		}
	}, object) + "_" + role
	if base[0] < 'A' || base[0] > 'Z' {
		base = "V_" + base
	}
	name := base
	for n := 2; p.used[name]; n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	p.used[name] = true

	return name
}
