package ddl

import (
	"regexp"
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
// default are dependencies; a value that already holds a placeholder (the database
// variable) stays.
func PortableOf(object, engine, ddl string) Portable {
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
		case p.Address == "on_cluster" || p.Address == "ttl" || strings.Contains(v, "${"):
		case strings.Contains(v, hidden):
			out.Places = append(out.Places, PortablePlace{Address: p.Address, Role: role.Name, Required: true})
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

// urlUserinfo matches the password of the userinfo of a URL in a string literal.
var urlUserinfo = regexp.MustCompile(`^('[a-zA-Z][a-zA-Z0-9+.-]*://[^:/@']*:)([^@']+)(@)`)

// MaskURLPasswords returns ddl with the password of each URL at a place written [HIDDEN],
// as releases from 26.3 show it: a portable dump masks it before the server formats the
// DDL, so that it reaches neither the query log of the server nor a file.
func MaskURLPasswords(ddl string) string {
	sts := sqlfile.Statements(ddl)
	if len(sts) == 0 {
		return ddl
	}
	var edits []edit
	for _, p := range sqlfile.Places(sts[0]) {
		v := ddl[p.Off:p.End]
		if m := urlUserinfo.FindStringSubmatchIndex(v); len(m) >= 6 && v[m[4]:m[5]] != hidden {
			edits = append(edits, edit{p.Off + m[4], p.Off + m[5], hidden})
		}
	}

	return apply(ddl, edits)
}
