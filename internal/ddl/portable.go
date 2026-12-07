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
	Role     string // the name of the place in its variable (sqlfile.PlaceRole)
	Value    string
	Required bool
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
	c, ok := sqlfile.ParseCreate(st)
	return classifyPortable(object, engine, ddl, dbVar, sqlfile.Places(st), sqlfile.NamedCollection(st), ok && c.Kind == sqlfile.Dictionary, sqlfile.SourceType(st))
}

func classifyPortable(object, engine, ddl, dbVar string, places []sqlfile.Place, collection string, dictionary bool, source string) Portable {
	var out Portable
	for _, p := range places {
		v := ddl[p.Off:p.End]
		role := sqlfile.PlaceRole(engine, p.Address)
		quoted := strings.HasPrefix(v, "'")
		switch {
		case p.Address == "on_cluster" || p.Address == "ttl":
		case role.Kind == sqlfile.RoleURL || strings.Contains(v, hidden):
			// a URL may hold a secret the dump cannot see: never its value
			out.Places = append(out.Places, PortablePlace{Address: p.Address, Role: role.Name, Required: true})
		case dbVar != "" && strings.Contains(v, "${"+dbVar+"}"):
		case role.Kind == sqlfile.RoleAddress && quoted:
			out.Places = append(out.Places, PortablePlace{
				Address: p.Address, Role: role.Name,
				Value: sqlfile.Unquote(v),
			})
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
	if nc := collection; nc != "" {
		out.Dependencies = append(out.Dependencies, Dependency{Kind: "named_collection", Name: nc, Object: object})
	}
	if dictionary {
		out.Unclassified = !sqlfile.KnownSource(source)
	} else if engine != "" {
		out.Unclassified = !sqlfile.Classified(engine)
	}

	return out
}
