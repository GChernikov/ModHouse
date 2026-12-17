package ddl

import (
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// PortablePlace is a place of an object that a portable dump writes as a variable: a
// value the server hides (Required: the dump cannot know it) or the address of a
// service (Value: what it is on the dumped database).
type PortablePlace struct {
	Address  string
	Value    string
	Required bool
	// Quoted: the value is a string literal (a port may be a number).
	Quoted bool
}

// Dependency is a resource of the environment an object names and a portable dump keeps
// as it is: a cluster, a storage policy, a named collection.
type Dependency struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Object string `json:"object"`
}

// Portable is what a portable dump finds in the DDL of an object (docs/spec/CLI.md,
// "schema dump"): the places it writes as variables, the dependencies on the
// environment, and whether its engine or source names the environment in places the
// dump does not know (Unclassified: to check by hand).
type Portable struct {
	Places       []PortablePlace
	Dependencies []Dependency
	Unclassified bool
}

// PortableOf classifies the places (sqlfile.Places) of ddl, the DDL of object with the
// engine as the dump writes it: a value with [HIDDEN] is required, the value of a place
// whose role is an address is a variable, a cluster and a storage policy other than
// default are dependencies; a value with the database variable dbVar, which the dump
// wrote itself, stays. Any other ${ in a value is what the server shows, not a
// placeholder.
func PortableOf(object, engine, ddl, dbVar string) Portable {
	var out Portable
	sts := sqlfile.Statements(ddl)
	if len(sts) == 0 {
		return out
	}
	st := sts[0]
	for _, p := range sqlfile.Places(st) {
		v := ddl[p.Off:p.End]
		role := sqlfile.PlaceRole(engine, p.Address)
		quoted := strings.HasPrefix(v, "'")
		switch {
		case p.Address == "on_cluster" || p.Address == "ttl":
		case secret(role, v):
			out.Places = append(out.Places, PortablePlace{Address: p.Address, Required: true, Quoted: true})
		case dbVar != "" && strings.Contains(v, "${"+dbVar+"}"):
		case role.Kind == sqlfile.RoleAddress:
			if pl, ok := addressPlace(p.Address, v); ok {
				out.Places = append(out.Places, pl)
			}
		case role.Kind == sqlfile.RoleCluster && quoted:
			out.Dependencies = append(out.Dependencies, Dependency{
				Kind: "cluster", Name: sqlfile.Unquote(v), Object: object,
			})
		case p.Address == "setting.storage_policy" && quoted && sqlfile.Unquote(v) != "default":
			out.Dependencies = append(out.Dependencies, Dependency{
				Kind: "storage_policy", Name: sqlfile.Unquote(v), Object: object,
			})
		}
	}
	if nc := sqlfile.NamedCollection(st); nc != "" {
		out.Dependencies = append(out.Dependencies, Dependency{Kind: "named_collection", Name: nc, Object: object})
	}
	if c, ok := sqlfile.ParseCreate(st); ok && c.Kind == sqlfile.Dictionary {
		out.Unclassified = !sqlfile.KnownSource(sqlfile.SourceType(st))
	} else if engine != "" {
		out.Unclassified = !sqlfile.Classified(engine)
	}

	return out
}

// addressPlace is the place of an address of value v: a string literal, or an unsigned
// integer (the PORT of a source); another expression stays as it is.
func addressPlace(address, v string) (PortablePlace, bool) {
	switch {
	case strings.HasPrefix(v, "'"):
		return PortablePlace{Address: address, Value: sqlfile.Unquote(v), Quoted: true}, true
	case v != "" && strings.Trim(v, "0123456789") == "":
		return PortablePlace{Address: address, Value: v}, true
	}

	return PortablePlace{}, false
}

// secret reports whether the value v of a place with the role is one the dump never
// writes: a credential, one the server hides, a URL (its credentials or query may hold a
// secret the dump cannot see).
func secret(role sqlfile.Role, v string) bool {
	return role.Kind == sqlfile.RoleURL || role.Kind == sqlfile.RoleSecret || strings.Contains(v, hidden)
}
