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
	// RoleAddress is where a service is (a broker, a host, a port) or a name in it that
	// differs between environments (a topic, a consumer group, a user): a variable with
	// the value of the dumped database.
	RoleAddress
	// RoleCluster is the name of a cluster of the server: a dependency of the environment.
	RoleCluster
	// RoleURL is a URL, which may hold a secret (credentials, a token in its query).
	RoleURL
	// RoleSecret is a credential (a password, a secret key): required, its value never
	// written, whether the server hides it or not.
	RoleSecret
)

// Role is what the value of a place of an object names.
type Role struct {
	Kind RoleKind
}

// engineRoles are the kinds of the arguments of engineArgs that are not RoleOther.
var engineRoles = map[string]map[int]RoleKind{
	"Distributed": {0: RoleCluster},
	"Kafka":       {0: RoleAddress, 1: RoleAddress, 2: RoleAddress},
	"S3":          {0: RoleURL},
	"S3Queue":     {0: RoleURL},
	"URL":         {0: RoleURL},
	"HDFS":        {0: RoleURL},
	"MySQL":       {0: RoleAddress, 4: RoleSecret},
	"PostgreSQL":  {0: RoleAddress, 4: RoleSecret},
}

// addressSettings are the settings of streaming engines that hold the address of their
// service, or a topic or a group in it.
var addressSettings = map[string]bool{
	"kafka_broker_list": true, "kafka_topic_list": true, "kafka_group_name": true,
	"rabbitmq_host_port": true,
}

// urlSettings are the settings whose value is a URL that may hold credentials.
var urlSettings = map[string]bool{"rabbitmq_address": true, "nats_url": true}

// secretSettings are the settings that hold a credential, which a server may show.
var secretSettings = map[string]bool{
	"kafka_sasl_password": true, "rabbitmq_password": true, "nats_password": true, "nats_token": true,
}

// sourceAddresses are the keys of the SOURCE of a dictionary whose value is RoleAddress.
var sourceAddresses = map[string]bool{"host": true, "port": true, "user": true, "db": true}

// PlaceRole returns the role of the value at a place (Place.Address) of an object with
// the engine: an argument of engineRoles, an address setting, a key of a dictionary
// SOURCE. A credential of the list (RoleSecret) is a secret whatever the server shows;
// any other value the server hides ('[HIDDEN]') is one too (ddl.PortableOf).
func PlaceRole(engine, address string) Role {
	switch kind, key, _ := strings.Cut(address, "."); kind {
	case "engine":
		n, err := strconv.Atoi(key)
		if err != nil {
			return Role{}
		}
		if _, ok := engineArgs[engine]; !ok {
			return Role{}
		}

		return Role{Kind: engineRoles[engine][n]}
	case "setting":
		switch {
		case addressSettings[key]:
			return Role{Kind: RoleAddress}
		case urlSettings[key]:
			return Role{Kind: RoleURL}
		case secretSettings[key]:
			return Role{Kind: RoleSecret}
		}
	case "source":
		switch {
		case key == "url":
			return Role{Kind: RoleURL}
		case key == "password":
			return Role{Kind: RoleSecret}
		case sourceAddresses[key]:
			return Role{Kind: RoleAddress}
		}
	}

	return Role{}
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

// SourceType returns the top-level dictionary source type.
func SourceType(st Statement) string {
	if c, ok := ParseCreate(st); ok && c.Kind == Dictionary {
		typ, _ := sourceSpec(st, c.End)
		return typ
	}
	return ""
}

// NamedCollection returns the collection in a table engine or dictionary SOURCE.
func NamedCollection(st Statement) string {
	c, ok := ParseCreate(st)
	if !ok {
		return ""
	}
	toks := st.Tokens
	switch c.Kind {
	case Table:
		i, ok := tableEngineHead(st, c.End)
		if ok && i+3 < len(toks) && collectionEngines[toks[i].Value] &&
			toks[i+1].Is("(") && toks[i+2].Kind == Word && (toks[i+3].Is(",") || toks[i+3].Is(")")) {
			return toks[i+2].Value
		}
	case Dictionary:
		_, fields := sourceSpec(st, c.End)
		for _, f := range fields {
			if toks[f[0]].Is("NAME") && f[2]-f[1] == 1 &&
				(toks[f[1]].IsName() || toks[f[1]].IsQuoted()) {
				if toks[f[1]].IsName() {
					return toks[f[1]].Value
				}
				return Unquote(toks[f[1]].Text)
			}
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
	if ok && c.Kind == Table {
		if i, ok := tableEngineHead(st, c.End); ok {
			return st.Tokens[i].Value
		}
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
