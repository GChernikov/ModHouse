package sqlfile

import (
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
)

const (
	kwIf       = "IF"
	kwNot      = "NOT"
	kwExists   = "EXISTS"
	kwDrop     = "DROP"
	kwCreate   = "CREATE"
	kwTable    = "TABLE"
	kwView     = "VIEW"
	kwDict     = "DICTIONARY"
	kwTables   = "TABLES"
	kwAlter    = "ALTER"
	kwInsert   = "INSERT"
	kwExchange = "EXCHANGE"
	kwRename   = "RENAME"
	kwReplace  = "REPLACE"
	kwAttach   = "ATTACH"
	kwDetach   = "DETACH"
	kwFunction = "FUNCTION"
)

// ObjectKind is the kind of a schema object.
type ObjectKind string

const (
	Table            ObjectKind = "table"
	View             ObjectKind = "view"
	MaterializedView ObjectKind = "materialized_view"
	Dictionary       ObjectKind = "dictionary"
	// Other is a kind modhouse does not model (LIVE VIEW, WINDOW VIEW, kinds of later
	// versions; docs/DESIGN.md, "Unknown object kinds").
	Other ObjectKind = "other"
)

// Create describes a recognized `CREATE [OR REPLACE] TABLE | VIEW | MATERIALIZED VIEW |
// DICTIONARY [IF NOT EXISTS] [db.]name` statement.
type Create struct {
	Kind ObjectKind
	// Words are the kind keywords of an Other kind, upper-cased ("WINDOW VIEW").
	Words       string
	Database    string // "" when unqualified
	Name        string
	OrReplace   bool
	IfNotExists bool
	OnCluster   bool
	Line        int
	// Off and End are the byte offsets of `[db.]name` in the source; At is the offset
	// of the kind keywords.
	Off, End, At int
}

// ParseCreate recognizes a CREATE statement of a table, view, materialized view or
// dictionary.
func ParseCreate(s Statement) (Create, bool) {
	if s.Keyword(0) != kwCreate {
		return Create{}, false
	}
	c := Create{Line: s.Line}
	i := kindAt(s)
	c.OrReplace = i > 1
	switch s.Keyword(i) {
	case kwTable:
		c.Kind = Table
	case kwView:
		c.Kind = View
	case kwDict:
		c.Kind = Dictionary
	case "MATERIALIZED":
		if s.Keyword(i+1) != kwView {
			return Create{}, false
		}
		c.Kind = MaterializedView
		i++
	default:
		return Create{}, false
	}
	i++
	if s.Keyword(i) == kwIf && s.Keyword(i+1) == kwNot && s.Keyword(i+2) == kwExists {
		c.IfNotExists = true
		i += 3
	}
	db, name, last, ok := objectNameAt(s, i)
	if !ok {
		return Create{}, false
	}
	c.Database, c.Name = db, name
	c.OnCluster = HasOnCluster(s)
	c.setOffsets(s, kindAt(s), i, last)

	return c, true
}

// kindAt is the token index of the kind keywords of a CREATE statement.
func kindAt(s Statement) int {
	if s.Keyword(1) == "OR" && s.Keyword(2) == "REPLACE" {
		return 3
	}

	return 1
}

// IsCreateFunction reports whether the statement is CREATE [OR REPLACE] FUNCTION.
func IsCreateFunction(s Statement) bool {
	return s.Keyword(0) == kwCreate && s.Keyword(kindAt(s)) == kwFunction
}

// setOffsets records the offsets of the kind keywords (token k) and of `[db.]name` (tokens i
// to last).
func (c *Create) setOffsets(s Statement, k, i, last int) {
	c.At, c.Off, c.End = s.Tokens[k].Off, s.Tokens[i].Off, s.Tokens[last].End
}

// ParseCreateOf is ParseCreate that also recognizes a CREATE of a kind it does not model
// when it creates the object name (the stem of its schema file): `CREATE [OR REPLACE]
// <kind words> [IF NOT EXISTS] [db.]name …`. Kinds come and go between server versions,
// so the words of the kind are not listed; the name tells where they end.
func ParseCreateOf(s Statement, name string) (Create, bool) {
	if c, ok := ParseCreate(s); ok || s.Keyword(0) != kwCreate {
		return c, ok
	}
	c := Create{Kind: Other, Line: s.Line}
	i := kindAt(s)
	c.OrReplace = i > 1
	var words []string
	for j := i; j < len(s.Tokens); j++ {
		if len(words) > 0 {
			if s.Keyword(j) == kwIf && s.Keyword(j+1) == kwNot && s.Keyword(j+2) == kwExists {
				c.IfNotExists = true
				j += 3
			}
			if db, n, last, ok := objectNameAt(s, j); ok && n == name {
				c.Words, c.Database, c.Name = strings.Join(words, " "), db, n
				c.OnCluster = HasOnCluster(s)
				c.setOffsets(s, i, j, last)

				return c, true
			}
			if c.IfNotExists {
				return Create{}, false
			}
		}
		if s.Keyword(j) == "" {
			return Create{}, false
		}
		words = append(words, s.Keyword(j))
	}

	return Create{}, false
}

// Drop describes `DROP TABLE | VIEW | DICTIONARY [IF EXISTS] [db.]name[, …]`.
type Drop struct {
	Kind     string // TABLE, VIEW or DICTIONARY
	Database string // of the first name
	Name     string // the first name
	// Names are all the names, the first one included (DROP TABLE a, b drops both).
	Names    []Name
	IfExists bool
	Line     int
}

// ParseDrop recognizes a DROP of a table, view (incl. materialized) or dictionary.
func ParseDrop(s Statement) (Drop, bool) {
	if s.Keyword(0) != kwDrop {
		return Drop{}, false
	}
	i := 1
	if s.Keyword(i) == "TEMPORARY" {
		i++
	}
	d := Drop{Kind: s.Keyword(i), Line: s.Line}
	switch d.Kind {
	case kwTable, kwView, kwDict:
	default:
		return Drop{}, false
	}
	i++
	if s.Keyword(i) == kwIf && s.Keyword(i+1) == kwExists {
		d.IfExists = true
		i += 2
	}
	for {
		db, name, last, ok := objectNameAt(s, i)
		if !ok {
			break
		}
		d.Names = append(d.Names, Name{db, name})
		if last+1 >= len(s.Tokens) || !s.Tokens[last+1].Is(",") {
			break
		}
		i = last + 2
	}
	if len(d.Names) == 0 {
		return Drop{}, false
	}
	d.Database, d.Name = d.Names[0].Database, d.Names[0].Name

	return d, true
}

// AlterAction is one comma-separated action of an ALTER TABLE statement that adds or
// drops a column, index or projection.
type AlterAction struct {
	Verb   string // ADD, DROP, or MATERIALIZE (of an INDEX or a PROJECTION)
	Target string // COLUMN, INDEX or PROJECTION
	Name   string // of the column, index or projection
	// Guarded is true when the action has IF NOT EXISTS (ADD) or IF EXISTS (DROP).
	Guarded bool
	Line    int
}

// Alter describes an `ALTER TABLE [db.]name ...` statement.
type Alter struct {
	Name    string
	Actions []AlterAction // ADD / DROP of COLUMN, INDEX, PROJECTION; MATERIALIZE INDEX, PROJECTION
	Line    int
}

// ParseAlter recognizes ALTER TABLE and lists its ADD / DROP COLUMN | INDEX | PROJECTION
// and MATERIALIZE INDEX | PROJECTION actions.
func ParseAlter(s Statement) (Alter, bool) {
	if s.Keyword(0) != kwAlter {
		return Alter{}, false
	}
	name, body, ok := alterHeader(s)
	if !ok {
		return Alter{}, false
	}
	a := Alter{Name: name, Line: s.Line}
	for _, cmd := range alterCommands(s, body) {
		a.addAction(s, cmd[0], cmd[1])
	}

	return a, true
}

// alterCommands returns the token ranges [from, to) of the commands of an ALTER whose
// first command starts at token body, split at the commas outside parentheses.
func alterCommands(s Statement, body int) [][2]int {
	var out [][2]int
	start := body
	for i, t := range topLevel(s.Tokens) {
		if i >= body && t.Is(",") {
			out = append(out, [2]int{start, i})
			start = i + 1
		}
	}

	return append(out, [2]int{start, len(s.Tokens)})
}

// alterHeader reads `ALTER TABLE [IF EXISTS] [db.]name [ON CLUSTER c]` and returns the
// object name, the index of its first command and whether the header was read.
func alterHeader(s Statement) (string, int, bool) {
	if s.Keyword(1) != kwTable {
		return "", 0, false
	}
	i := 2
	if s.Keyword(i) == kwIf && s.Keyword(i+1) == kwExists {
		i += 2
	}
	_, name, last, ok := objectNameAt(s, i)
	if !ok {
		return "", 0, false
	}
	body := last + 1
	if s.Keyword(body) == "ON" && s.Keyword(body+1) == "CLUSTER" {
		body += 3
	}

	return name, body, true
}

// addAction inspects tokens [from, to) for `ADD|DROP COLUMN|INDEX|PROJECTION` and
// `MATERIALIZE INDEX|PROJECTION`.
func (a *Alter) addAction(s Statement, from, to int) {
	for i := from; i < to-1; i++ {
		verb := s.Keyword(i)
		if verb != "ADD" && verb != kwDrop && verb != "MATERIALIZE" {
			continue
		}
		target := s.Keyword(i + 1)
		if target != "COLUMN" && target != "INDEX" && target != "PROJECTION" ||
			verb == "MATERIALIZE" && target == "COLUMN" {
			continue
		}
		act := AlterAction{Verb: verb, Target: target, Line: s.Tokens[i].Line}
		n := i + 2
		switch {
		case verb == "ADD" && s.Keyword(n) == kwIf && s.Keyword(n+1) == kwNot && s.Keyword(n+2) == kwExists:
			act.Guarded, n = true, n+3
		case verb == kwDrop && s.Keyword(n) == kwIf && s.Keyword(n+1) == kwExists:
			act.Guarded, n = true, n+2
		}
		if n < to && s.Tokens[n].IsName() {
			act.Name = s.Tokens[n].Value
		}
		a.Actions = append(a.Actions, act)

		return
	}
}

// OnClusterVerbs are the first keywords of the statements that accept ON CLUSTER on
// every supported server version; TestOnClusterVerbs pins the list against the server
// (formatQuery), together with verbs the server refuses ON CLUSTER after.
var OnClusterVerbs = []string{
	kwCreate, kwAlter, kwDrop, kwRename, "TRUNCATE", kwExchange, "ATTACH", "DETACH", "OPTIMIZE", "DELETE", "UPDATE",
	"UNDROP", "SYSTEM", "GRANT", "REVOKE", "KILL", "BACKUP", "RESTORE",
}

// AcceptsOnCluster reports whether the statement starts with a verb of OnClusterVerbs
// and is not a command of a refreshable view (SYSTEM REFRESH | WAIT | STOP | START |
// CANCEL VIEW[S]), which the server parses without ON CLUSTER only.
func AcceptsOnCluster(s Statement) bool {
	if s.Keyword(0) == "SYSTEM" && (s.Keyword(2) == "VIEW" || s.Keyword(2) == "VIEWS") {
		return false
	}

	return slices.Contains(OnClusterVerbs, s.Keyword(0))
}

// HasOnCluster reports whether the statement has an `ON CLUSTER <name>` clause: the
// words ON CLUSTER at parenthesis depth 0, followed by a name (word, quoted identifier
// or string) that is not the start of an expression (`ON cluster = 1` of a JOIN), before
// the query of the statement (a SELECT or WITH at depth 0).
func HasOnCluster(s Statement) bool { return onClusterAt(s) >= 0 }

// onClusterAt returns the index of the cluster name of the statement's ON CLUSTER
// (outside parentheses and before a query), -1 when it has none.
func onClusterAt(s Statement) int {
	for i, t := range topLevel(s.Tokens) {
		switch {
		case t.Is("SELECT"), t.Is("WITH"):
			return -1
		case t.Is("ON") && i+2 < len(s.Tokens) && s.Tokens[i+1].Is("CLUSTER") && clusterName(s, i+2):
			return i + 2
		}
	}

	return -1
}

// clusterName reports whether token i is a cluster name: a word, quoted identifier or
// string not followed by punctuation that would make it part of an expression.
func clusterName(s Statement, i int) bool {
	switch s.Tokens[i].Kind {
	case Word, Ident, String:
	default:
		return false
	}
	if i+1 == len(s.Tokens) {
		return true
	}
	next := s.Tokens[i+1]

	return next.Kind != Punct || next.Is("(") || next.Is(",")
}

// objectName reads `name` or `db.name` (quoted or not) at token i.
func objectName(s Statement, i int) (string, string, bool) {
	db, name, _, ok := objectNameAt(s, i)

	return db, name, ok
}

// objectNameAt is objectName that also returns the index of the last token of the
// name. The database may be a placeholder: ${NAME}.name (the database variable of a
// project, unexpanded).
func objectNameAt(s Statement, i int) (string, string, int, bool) {
	first, n := PlaceholderAt(s.Tokens, i)
	if n > 0 {
		first = "${" + first + "}"
	} else {
		var ok bool
		if first, ok = nameAt(s, i); !ok {
			return "", "", 0, false
		}
		n = 1
	}
	if j := i + n; j+1 < len(s.Tokens) && s.Tokens[j].Is(".") {
		if second, ok := nameAt(s, j+1); ok {
			return first, second, j + 1, true
		}
	}
	if n > 1 {
		return "", "", 0, false // a placeholder is not a name
	}

	return "", first, i, true
}

// PlaceholderAt returns the NAME of ${NAME} written as tokens from toks[i] ($ { NAME },
// adjacent) and the number of its tokens, 0 when there is none.
func PlaceholderAt(toks []Token, i int) (string, int) {
	if i+3 >= len(toks) || !toks[i].Is("$") || !toks[i+1].Is("{") || toks[i+2].Kind != Word ||
		!toks[i+3].Is("}") || toks[i+1].Off != toks[i].End || toks[i+3].Off != toks[i+2].End {
		return "", 0
	}

	return toks[i+2].Text, 4
}

func nameAt(s Statement, i int) (string, bool) {
	if i >= len(s.Tokens) {
		return "", false
	}
	t := s.Tokens[i]
	if !t.IsName() {
		return "", false
	}

	return t.Value, true
}

// Source is what the source of a CREATE statement tells about the object: its kind
// (table, view, mv, rmv, dict, as docs/DESIGN.md "Kinds and policies" names them) and
// its engine as system.tables would show it. The server tells both after install;
// before it (lint, the order of a scratch install) the source is all there is.
func Source(c Create, text string) (string, string) {
	switch c.Kind {
	case View:
		return kind.View, "View"
	case Dictionary:
		return kind.Dict, "Dictionary"
	case MaterializedView:
		if ScanRefs(text).Refresh {
			return kind.RMV, "MaterializedView"
		}

		return kind.MV, "MaterializedView"
	case Other:
		return kind.Other, ""
	default:
		return kind.Table, ScanRefs(text).Engine
	}
}

// Writes reports whether a statement writes data: an INSERT, or a CREATE that fills
// its object (POPULATE, a refreshable view, CREATE TABLE … AS SELECT).
func Writes(s Statement) bool {
	switch s.Keyword(0) {
	case kwInsert:
		return true
	case kwCreate:
	default:
		return false
	}
	c, ok := ParseCreate(s)
	if !ok {
		return false
	}
	for i, t := range topLevel(s.Tokens) {
		switch {
		case t.Is("POPULATE"), t.Is("REFRESH") && c.Kind == MaterializedView:
			return true
		case c.Kind == Table && t.Is("AS") && i+1 < len(s.Tokens) &&
			(s.Tokens[i+1].Is("SELECT") || s.Tokens[i+1].Is("WITH")):
			return true
		}
	}

	return false
}
