package ddl

import (
	"regexp"
	"slices"
	"strings"
)

// Kind is the dump kind of an object (docs/spec/CLI.md, "dump"); the default phase
// names equal the kinds.
type Kind string

const (
	KindTable    Kind = "table"
	KindDict     Kind = "dict"
	KindView     Kind = "view"
	KindMV       Kind = "mv"
	KindRMV      Kind = "rmv"
	KindSource   Kind = "source"
	KindSourceMV Kind = "source_mv"
	KindSink     Kind = "sink"
	KindSinkMV   Kind = "sink_mv"
)

// Kinds lists every kind.
func Kinds() []Kind {
	return []Kind{KindTable, KindDict, KindView, KindMV, KindRMV, KindSource, KindSourceMV, KindSink, KindSinkMV}
}

// Object kinds of schema.lock.
const (
	LockTable            = "table"
	LockView             = "view"
	LockMaterializedView = "materialized_view"
	LockDictionary       = "dictionary"
)

const (
	engineView       = "View"
	engineMV         = "MaterializedView"
	engineDictionary = "Dictionary"
	engineLiveView   = "LiveView"
	engineWindowView = "WindowView"
)

// externalEngines connect to systems outside ClickHouse (docs/spec/MODULE_FORMAT.md,
// rule external_engines_tagged).
var externalEngines = []string{
	"Kafka", "RabbitMQ", "NATS", "S3Queue", "AzureQueue", "FileLog", "MySQL",
	"MaterializedMySQL", "PostgreSQL", "MaterializedPostgreSQL", "MongoDB", "Redis", "URL", "S3",
	"AzureBlobStorage", "HDFS", "JDBC", "ODBC", "Hive", "Iceberg", "DeltaLake", "Hudi",
}

// IsExternal reports whether the engine connects to an external system.
func IsExternal(engine string) bool { return slices.Contains(externalEngines, engine) }

// LockKind returns the schema.lock kind of an engine.
func LockKind(engine string) string {
	switch engine {
	case engineView, engineLiveView, engineWindowView:
		return LockView
	case engineMV:
		return LockMaterializedView
	case engineDictionary:
		return LockDictionary
	default:
		return LockTable
	}
}

var (
	refreshRe = regexp.MustCompile(`(?is)^\s*CREATE\s+MATERIALIZED\s+VIEW\s+\S+\s+REFRESH\b`)
	mvToRe    = regexp.MustCompile("(?is)^\\s*CREATE\\s+MATERIALIZED\\s+VIEW\\s+" + identRe +
		`(?:\s+REFRESH\s[^(]*?)?(?:\s+APPEND)?\s+TO\s+(` + identRe + `)`)
)

// Classify returns the dump kind of every table; ddl holds SHOW CREATE output by name.
func Classify(tables []Table, ddl map[string]string) map[string]Kind {
	engines := make(map[string]string, len(tables))
	for _, t := range tables {
		engines[t.Name] = t.Engine
	}
	// MV → tables it reads from, and the targets of MVs.
	sources := make(map[string][]string)
	targets := make(map[string]bool)
	for _, t := range tables {
		for _, d := range t.Dependents {
			sources[d] = append(sources[d], t.Name)
		}
		if t.Engine == engineMV {
			if to := mvTarget(ddl[t.Name]); to != "" {
				targets[to] = true
			}
		}
	}

	out := make(map[string]Kind, len(tables))
	for _, t := range tables {
		switch {
		case t.Engine == engineDictionary:
			out[t.Name] = KindDict
		case LockKind(t.Engine) == LockView:
			out[t.Name] = KindView
		case t.Engine == engineMV:
			out[t.Name] = classifyMV(ddl[t.Name], sources[t.Name], engines)
		case IsExternal(t.Engine) && targets[t.Name] && len(t.Dependents) == 0:
			out[t.Name] = KindSink
		case IsExternal(t.Engine):
			out[t.Name] = KindSource
		default:
			out[t.Name] = KindTable
		}
	}

	return out
}

func classifyMV(ddl string, sources []string, engines map[string]string) Kind {
	if refreshRe.MatchString(ddl) {
		return KindRMV
	}
	for _, s := range sources {
		if IsExternal(engines[s]) {
			return KindSourceMV
		}
	}
	if to := mvTarget(ddl); to != "" && IsExternal(engines[to]) {
		return KindSinkMV
	}

	return KindMV
}

// mvTarget returns the unqualified name after TO of a materialized view, "" without TO.
func mvTarget(ddl string) string {
	name := mvTargetRef(ddl)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}

	return name
}

// mvTargetRef returns the table after TO of a (refreshable) materialized view,
// unquoted and qualified as written ("db.name" or "name"), "" without TO.
func mvTargetRef(ddl string) string {
	m := mvToRe.FindStringSubmatch(ddl)
	if m == nil {
		return ""
	}

	return unquoteIdent(m[1])
}
