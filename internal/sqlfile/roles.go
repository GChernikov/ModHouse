package sqlfile

import (
	"strconv"
	"strings"
)

// RoleKind is what kind of resource of an environment the value of a place names.
type RoleKind int

const (
	// RoleOther is a value that stays as it is in a portable dump.
	RoleOther RoleKind = iota
	// RoleAddress is the address of a service: a broker, a host, a URL.
	RoleAddress
	// RoleCluster is the name of a cluster of the server: a dependency of the environment.
	RoleCluster
	// RoleURL is a URL, which may hold a secret (credentials, a token in its query).
	RoleURL
)

// Role is what the value of a place of an object names: a name for its variable and the
// kind of resource.
type Role struct {
	Name string
	Kind RoleKind
}

// engineRoles name the arguments of engineArgs.
var engineRoles = map[string]map[int]Role{
	"Distributed": {0: {"CLUSTER", RoleCluster}},
	"FileLog":     {0: {"PATH", RoleOther}},
	"Kafka":       {0: {"BROKER_LIST", RoleAddress}, 1: {"TOPIC_LIST", RoleOther}, 2: {"GROUP_NAME", RoleOther}},
	"S3":          {0: {"URL", RoleURL}, 1: {"ACCESS_KEY_ID", RoleOther}, 2: {"SECRET_ACCESS_KEY", RoleOther}},
	"S3Queue":     {0: {"URL", RoleURL}, 1: {"ACCESS_KEY_ID", RoleOther}, 2: {"SECRET_ACCESS_KEY", RoleOther}},
	"URL":         {0: {"URL", RoleURL}},
	"HDFS":        {0: {"URI", RoleURL}},
	"MySQL":       {0: {"HOST_PORT", RoleAddress}, 3: {"USER", RoleOther}, 4: {"PASSWORD", RoleOther}},
	"PostgreSQL":  {0: {"HOST_PORT", RoleAddress}, 3: {"USER", RoleOther}, 4: {"PASSWORD", RoleOther}},
}

// addressSettings are the settings of streaming engines that hold the address of their
// service.
var addressSettings = map[string]bool{
	"kafka_broker_list": true, "rabbitmq_host_port": true, "rabbitmq_address": true, "nats_url": true,
}

// PlaceRole returns the role of the value at a place (Place.Address) of an object with
// the engine: an argument of engineRoles, an address setting, the host or URL of a
// dictionary SOURCE. A secret is told by the server, which hides it ('[HIDDEN]'), not by
// its role.
func PlaceRole(engine, address string) Role {
	switch kind, key, _ := strings.Cut(address, "."); kind {
	case "engine":
		n, err := strconv.Atoi(key)
		if err != nil {
			return Role{Name: "ENGINE_" + key}
		}
		if strings.HasPrefix(engine, "Replicated") && strings.HasSuffix(engine, "MergeTree") {
			return Role{Name: []string{"ZOO_PATH", "REPLICA_NAME"}[min(n, 1)]}
		}
		if r, ok := engineRoles[engine][n]; ok {
			return r
		}

		return Role{Name: "ENGINE_" + key}
	case "setting":
		r := Role{Name: strings.ToUpper(key)}
		if addressSettings[key] {
			r.Kind = RoleAddress
		}

		return r
	case "source":
		r := Role{Name: "SOURCE_" + strings.ToUpper(key)}
		switch key {
		case "host":
			r.Kind = RoleAddress
		case "url":
			r.Kind = RoleURL
		}

		return r
	default:
		return Role{Name: strings.ToUpper(kind)}
	}
}

// localEngines are the engines whose data lives on the server and that name no resource
// of an environment: a portable dump needs nothing of them.
var localEngines = map[string]bool{
	"Memory": true, "Log": true, "TinyLog": true, "StripeLog": true, "Null": true, "Set": true, "Join": true,
	"Buffer": true, "Dictionary": true, "View": true, "MaterializedView": true, "Merge": true,
	"GenerateRandom": true, "Distributed": true,
}

// settingEngines are the engines configured by their settings, whose address settings
// (addressSettings) and hidden secrets a portable dump recognizes.
var settingEngines = map[string]bool{"Kafka": true, "RabbitMQ": true, "NATS": true}

// Classified reports whether a portable dump knows the places of an engine that name
// the environment: a local engine, one of engineRoles, one configured by its settings,
// any MergeTree.
func Classified(engine string) bool {
	_, roles := engineRoles[engine]

	return localEngines[engine] || roles || settingEngines[engine] || strings.HasSuffix(engine, "MergeTree")
}

// knownSources are the types of the SOURCE of a dictionary whose places that name the
// environment a portable dump knows (sourceKeys).
var knownSources = map[string]bool{"CLICKHOUSE": true, "MYSQL": true, "POSTGRESQL": true, "HTTP": true, "NULL": true}

// KnownSource reports whether a portable dump knows a type of dictionary SOURCE.
func KnownSource(typ string) bool { return knownSources[typ] }

// SourceType returns the type of the SOURCE of a CREATE DICTIONARY, upper-cased: "" for
// another statement.
func SourceType(st Statement) string {
	c, ok := ParseCreate(st)
	if !ok || c.Kind != Dictionary {
		return ""
	}
	for k, t := range topLevel(st.Tokens) {
		if t.Off >= c.End && t.Is("SOURCE") && k+2 < len(st.Tokens) && st.Tokens[k+1].Is("(") &&
			st.Tokens[k+2].IsName() {
			return strings.ToUpper(st.Tokens[k+2].Value)
		}
	}

	return ""
}

// NamedCollection returns the named collection a CREATE names for its connection: the
// first argument of its engine written as a name (Kafka(my_collection), S3(nc, …)), or
// the NAME of the SOURCE of a dictionary; "" when it names none.
func NamedCollection(st Statement) string {
	c, ok := ParseCreate(st)
	if !ok {
		return ""
	}
	for k, t := range topLevel(st.Tokens) {
		switch {
		case t.Off < c.End:
		case c.Kind == Table && t.Is("ENGINE"):
			return engineCollection(st.Tokens, k+1)
		case c.Kind == Dictionary && t.Is("SOURCE"):
			return sourceCollection(st.Tokens, k+3)
		}
	}

	return ""
}

// engineCollection returns the first argument of `[=] Engine(name, …)` from toks[i]
// when the engine takes a named collection and the argument is a name.
func engineCollection(toks []Token, i int) string {
	if i < len(toks) && toks[i].Is("=") {
		i++
	}
	if i+3 < len(toks) && toks[i].IsName() && collectionEngines[toks[i].Value] && toks[i+1].Is("(") &&
		toks[i+2].Kind == Word && (toks[i+3].Is(",") || toks[i+3].Is(")")) {
		return toks[i+2].Value
	}

	return ""
}

// sourceCollection returns the NAME of the type of a SOURCE whose parentheses open at
// toks[open].
func sourceCollection(toks []Token, open int) string {
	if open >= len(toks) || !toks[open].Is("(") {
		return ""
	}
	for i := open + 1; i+1 < closingParen(toks, open); i++ {
		if toks[i].Is("NAME") && (toks[i+1].IsName() || toks[i+1].IsQuoted()) {
			return Unquote(toks[i+1].Text)
		}
	}

	return ""
}

// collectionEngines are the engines that take a named collection as their first
// argument.
var collectionEngines = map[string]bool{
	"Kafka": true, "RabbitMQ": true, "NATS": true, "S3": true, "S3Queue": true, "URL": true, "HDFS": true,
	"MySQL": true, "PostgreSQL": true, "MongoDB": true, "Redis": true, "AzureBlobStorage": true, "AzureQueue": true,
}

// EngineOf returns the engine of a CREATE TABLE as written (ENGINE = Name), "" for
// another statement.
func EngineOf(st Statement) string {
	c, ok := ParseCreate(st)
	if !ok || c.Kind != Table {
		return ""
	}
	toks := st.Tokens
	for k, t := range topLevel(toks) {
		if t.Off < c.End || !t.Is("ENGINE") {
			continue
		}
		i := k + 1
		if i < len(toks) && toks[i].Is("=") {
			i++
		}
		if i < len(toks) && toks[i].IsName() {
			return toks[i].Value
		}

		return ""
	}

	return ""
}

// URLPlaces returns the places of a statement whose value is a URL: the URL argument of an
// engine of engineRoles, the url of a dictionary SOURCE. Its credentials and query may
// hold a secret, which releases before 26.3 show.
func URLPlaces(st Statement) []Place {
	engine := EngineOf(st)
	var out []Place
	for _, p := range Places(st) {
		if PlaceRole(engine, p.Address).Kind == RoleURL {
			out = append(out, p)
		}
	}

	return out
}
