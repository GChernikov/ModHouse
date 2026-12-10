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
	// Prefix permits delimiter-aligned identifier prefixes, not arbitrary
	// string splitting. It is set by semantic classification.
	Prefix bool
	// Scope separates resource families even when their SQL roles coincide.
	// Empty uses the enclosing engine.
	Scope string
}

func (p PortablePlace) ResourceScope(engine string) string {
	if p.Scope != "" {
		return p.Scope
	}
	return engine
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
	return portableOf(object, engine, ddl, dbVar, false)
}

// ParameterizationOf includes resource identifiers eligible for the new
// project-wide planner. PortableOf retains the existing CLI contract until
// the planner is integrated and verified.
func ParameterizationOf(object, engine, ddl, dbVar string) Portable {
	return portableOf(object, engine, ddl, dbVar, true)
}

func portableOf(object, engine, ddl, dbVar string, identifiers bool) Portable {
	var out Portable
	sts := sqlfile.Statements(ddl)
	if len(sts) == 0 {
		return out
	}
	st := sts[0]
	for _, p := range sqlfile.Places(st) {
		v := ddl[p.Off:p.End]
		role := sqlfile.PlaceRole(engine, p.Address)
		prefix := false
		scope := ""
		if identifiers {
			switch sqlfile.SourceType(st) {
			case "CLICKHOUSE", "MYSQL", "POSTGRESQL":
				scope = sqlfile.SourceType(st) + "_SOURCE"
				switch p.Address {
				case "source.host":
					role = sqlfile.Role{Name: "HOST", Kind: sqlfile.RoleAddress}
				case "source.user":
					role = sqlfile.Role{Name: "USER", Kind: sqlfile.RoleAddress}
				case "source.password":
					// Never export a credential even when the server reveals it.
					role = sqlfile.Role{Name: "PASSWORD", Kind: sqlfile.RoleURL}
				}
			}
		}
		if identifiers && engine == "Kafka" {
			switch p.Address {
			case "engine.0", "setting.kafka_broker_list":
				role = sqlfile.Role{Name: "BROKERS", Kind: sqlfile.RoleAddress}
			case "engine.1", "setting.kafka_topic_list":
				role = sqlfile.Role{Name: "TOPIC", Kind: sqlfile.RoleAddress}
				prefix = true
			case "engine.2", "setting.kafka_group_name":
				role = sqlfile.Role{Name: "GROUP", Kind: sqlfile.RoleAddress}
				prefix = true
			}
		}
		quoted := strings.HasPrefix(v, "'")
		switch {
		case p.Address == "on_cluster" || p.Address == "ttl":
		case role.Kind == sqlfile.RoleURL || strings.Contains(v, hidden):
			// a URL may hold a secret the dump cannot see: never its value
			out.Places = append(out.Places, PortablePlace{Address: p.Address, Role: role.Name, Required: true, Scope: scope})
		case dbVar != "" && strings.Contains(v, "${"+dbVar+"}"):
		case role.Kind == sqlfile.RoleAddress && quoted:
			out.Places = append(out.Places, PortablePlace{
				Address: p.Address, Role: role.Name,
				Value: sqlfile.Unquote(v), Prefix: prefix, Scope: scope,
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
