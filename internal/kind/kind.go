// Package kind names the kinds of ClickHouse objects as modhouse tells them apart
// (docs/DESIGN.md, "Kinds and policies"): what a CREATE statement creates, what the
// server lists in system.tables, what a policy or a naming pattern selects. It is the
// vocabulary shared by the text of SQL (sqlfile), the model of the server (ddl) and the
// model of the project (project), and imports nothing.
package kind

const (
	Table = "table"
	View  = "view"
	MV    = "mv"
	RMV   = "rmv"
	Dict  = "dict"
	Other = "other"
)
