package ddl

import (
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

const (
	engineView        = "View"
	engineMV          = "MaterializedView"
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
		return project.KindDict
	case engine == engineView:
		return project.KindView
	case engine == engineMV && sqlfile.ScanRefs(create).Refresh:
		return project.KindRMV
	case engine == engineMV:
		return project.KindMV
	case strings.HasPrefix(head, "CREATE TABLE"):
		return project.KindTable
	default:
		return project.KindOther
	}
}
