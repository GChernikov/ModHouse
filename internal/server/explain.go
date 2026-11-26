package server

import (
	"errors"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// hints explain the errors of the server a check of a project meets on its test server
// by their code (docs/research/SERVER_FACTS.md, "What the source says about releases
// and tests"): what the server lacks, not what the schema does wrong.
var hints = map[int32]string{
	56: "the server has no such table engine: removed in a newer release (LIVE VIEW, WINDOW VIEW) or " +
		"not built in; run the checks on the version of production",
	115: "the server does not know the setting: from a newer release, or of another kind of settings " +
		"(MergeTree, server); run the checks on the version of production",
	225: "Keeper is not configured on this server: Replicated engines and ON CLUSTER need it",
	336: "the server has no such database engine: removed in a newer release (Lazy) or not built in",
	344: "a feature disabled on this server: the message names the setting that enables it; enable it in " +
		"the profile of the test server and of production alike",
	452: "a constraint of the profile forbids the value of the setting (from 26.10 allow_feature_tier is " +
		"enforced on SQL profiles too)",
	472: "the setting is read-only in the profile of the user (a constraint, or readonly)",
	489: "the dictionary definition is refused: check its SOURCE, LAYOUT and LIFETIME on this release",
	717: "an experimental feature: allowed by a setting of tier Experimental (system.settings), which " +
		"production needs too",
}

// Explain returns what the code of a ClickHouse exception in err means for a check of a
// project, "" for another error.
func Explain(err error) string {
	var ex *clickhouse.Exception
	if !errors.As(err, &ex) {
		return ""
	}

	return hints[ex.Code]
}
