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
}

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

// liveSource returns the DDL of an object as the server shows it, the passwords of its
// URLs masked in a portable dump: before the server formats it, so that they reach
// neither its query log nor a file.
func (d *Dump) liveSource(raw string) string {
	if d.Portable == nil {
		return raw
	}

	return ddl.MaskURLPasswords(raw)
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
	found := ddl.PortableOf(t.Name, t.Engine, content)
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
	content, err := ddl.Bind(content, bound, false)
	if err != nil {
		return "", "", err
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
