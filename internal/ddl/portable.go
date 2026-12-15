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
	// Kept are places that may name the environment and that the dump keeps as written
	// (keptPlace): their values are the source's.
	Kept []PortablePlace
}

const engineKafka = "Kafka"

// keptPlace reports whether a portable dump keeps the value at address as written but
// lists it for review: the topics, the consumer group and the user of a Kafka table, the
// user of a dictionary source.
func keptPlace(engine, address string) bool {
	switch address {
	case "setting.kafka_topic_list", "setting.kafka_group_name", "setting.kafka_sasl_username", "source.user":
		return true
	case "engine.1", "engine.2":
		return engine == engineKafka
	default:
		return false
	}
}

// nested reports whether the DDL of a table has a column of type Nested: the server
// stores and shows it so only when the table was created with flatten_nested = 0, and a
// session with the default (1) creates arrays from the same text.
func nested(st sqlfile.Statement) bool {
	toks := st.Tokens
	for i := 0; i+1 < len(toks); i++ {
		if toks[i].Kind == sqlfile.Word && strings.EqualFold(toks[i].Text, "Nested") && toks[i+1].Is("(") {
			return true
		}
	}

	return false
}

// HasNested is nested of the first statement of ddl.
func HasNested(ddl string) bool {
	sts := sqlfile.Statements(ddl)

	return len(sts) > 0 && nested(sts[0])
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
		out.classify(object, engine, ddl[p.Off:p.End], p.Address, dbVar)
	}
	if nested(st) {
		out.Dependencies = append(out.Dependencies,
			Dependency{Kind: "setting", Name: "flatten_nested = 0", Object: object})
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

// classify adds the place at address of object, whose value as the dump writes it is v,
// to what out found (PortableOf).
func (out *Portable) classify(object, engine, v, address, dbVar string) {
	role := sqlfile.PlaceRole(engine, address)
	quoted := strings.HasPrefix(v, "'")
	switch {
	case address == "on_cluster" || address == "ttl":
	case role.Kind == sqlfile.RoleURL || strings.Contains(v, hidden):
		// a URL may hold a secret the dump cannot see: never its value
		out.Places = append(out.Places, PortablePlace{Address: address, Role: role.Name, Required: true})
	case dbVar != "" && strings.Contains(v, "${"+dbVar+"}"):
	case role.Kind == sqlfile.RoleAddress && quoted:
		out.Places = append(out.Places, PortablePlace{Address: address, Role: role.Name, Value: sqlfile.Unquote(v)})
	case role.Kind == sqlfile.RoleCluster && quoted:
		out.Dependencies = append(out.Dependencies,
			Dependency{Kind: "cluster", Name: sqlfile.Unquote(v), Object: object})
	case keptPlace(engine, address) && quoted:
		out.Kept = append(out.Kept, PortablePlace{Address: address, Role: role.Name, Value: sqlfile.Unquote(v)})
	case address == "setting.storage_policy" && quoted && sqlfile.Unquote(v) != "default":
		out.Dependencies = append(out.Dependencies,
			Dependency{Kind: "storage_policy", Name: sqlfile.Unquote(v), Object: object})
	}
}
