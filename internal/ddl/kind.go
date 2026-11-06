package ddl

import (
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Kinds of objects as the server tells them (docs/DESIGN.md, "Kinds and policies"),
// recorded in schema.lock and matched by policies.
const (
	KindTable = "table"
	KindView  = "view"
	KindMV    = "mv"
	KindRMV   = "rmv"
	KindDict  = "dict"
	KindOther = "other"
)

const (
	engineView        = "View"
	engineMV          = "MaterializedView"
	engineDictionary  = "Dictionary"
	engineBuffer      = "Buffer"
	engineDistributed = "Distributed"
)

// KindOf returns the kind of an object from its engine (system.tables) and DDL
// (create_table_query): a dictionary is created by CREATE DICTIONARY, a table with the
// Dictionary engine is a table; a materialized view with REFRESH is an rmv. An object
// that is neither a table, a view, a materialized view nor a dictionary (LIVE VIEW,
// WINDOW VIEW, kinds of later versions) is other.
func KindOf(engine, create string) string {
	words := strings.Fields(create)
	switch head := strings.ToUpper(strings.Join(words[:min(2, len(words))], " ")); {
	case strings.HasPrefix(head, "CREATE DICTIONARY"):
		return KindDict
	case engine == engineView:
		return KindView
	case engine == engineMV && sqlfile.ScanRefs(create).Refresh:
		return KindRMV
	case engine == engineMV:
		return KindMV
	case strings.HasPrefix(head, "CREATE TABLE"):
		return KindTable
	default:
		return KindOther
	}
}

// mvTarget returns the unqualified name after TO of a materialized view, "" without TO.
func mvTarget(ddl string) string {
	for _, r := range sqlfile.ScanRefs(ddl).Refs {
		if r.Kind == sqlfile.RefTo {
			return r.Name
		}
	}

	return ""
}
