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

// engineRoles is the catalog of parameterizable engine arguments and their portable-dump roles.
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

func replicatedMergeTree(engine string)bool {
 return strings.HasPrefix(engine,"Replicated")&&strings.HasSuffix(engine,"MergeTree")
}
func engineArgumentAllowed(engine string,n int)bool{
 if replicatedMergeTree(engine){return n==0||n==1}
 _,ok:=engineRoles[engine][n]
 return ok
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
		if replicatedMergeTree(engine) {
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

// SourceType returns the top-level dictionary source type.
 func SourceType(st Statement)string{
  if c,ok:=ParseCreate(st);ok&&c.Kind==Dictionary{
   typ,_:=sourceSpec(st,c.End);return typ
  }
  return ""
 }

 // NamedCollection returns the collection in a table engine or dictionary SOURCE.
 func NamedCollection(st Statement)string{
  c,ok:=ParseCreate(st)
  if !ok{return ""}
  toks:=st.Tokens
  switch c.Kind{
  case Table:
   i,ok:=tableEngineHead(st,c.End)
   if ok&&i+3<len(toks)&&collectionEngines[toks[i].Value]&&toks[i+1].Is("(")&&toks[i+2].Kind==Word&&(toks[i+3].Is(",")||toks[i+3].Is(")")){return toks[i+2].Value}
  case Dictionary:
   _,fields:=sourceSpec(st,c.End)
   for _,f:=range fields{
    if toks[f[0]].Is("NAME")&&f[2]-f[1]==1&&(toks[f[1]].IsName()||toks[f[1]].IsQuoted()){return Unquote(toks[f[1]].Text)}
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
 c,ok:=ParseCreate(st)
 if ok&&c.Kind==Table{
  if i,ok:=tableEngineHead(st,c.End);ok{return st.Tokens[i].Value}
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
