package sqlfile

const (
	kwIf     = "IF"
	kwNot    = "NOT"
	kwExists = "EXISTS"
	kwDrop   = "DROP"
	kwCreate = "CREATE"
	kwTable  = "TABLE"
	kwView   = "VIEW"
)

// ObjectKind is the kind of a schema object.
type ObjectKind string

const (
	Table            ObjectKind = "table"
	View             ObjectKind = "view"
	MaterializedView ObjectKind = "materialized_view"
	Dictionary       ObjectKind = "dictionary"
)

// Create describes a recognized `CREATE [OR REPLACE] TABLE | VIEW | MATERIALIZED VIEW |
// DICTIONARY [IF NOT EXISTS] [db.]name` statement.
type Create struct {
	Kind        ObjectKind
	Database    string // "" when unqualified
	Name        string
	OrReplace   bool
	IfNotExists bool
	OnCluster   bool
	Line        int
}

// ParseCreate recognizes a CREATE statement of a table, view, materialized view or
// dictionary.
func ParseCreate(s Statement) (Create, bool) {
	if s.Keyword(0) != kwCreate {
		return Create{}, false
	}
	c := Create{Line: s.Line}
	i := 1
	if s.Keyword(i) == "OR" && s.Keyword(i+1) == "REPLACE" {
		c.OrReplace = true
		i += 2
	}
	switch s.Keyword(i) {
	case kwTable:
		c.Kind = Table
	case kwView:
		c.Kind = View
	case "DICTIONARY":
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
	db, name, ok := objectName(s, i)
	if !ok {
		return Create{}, false
	}
	c.Database, c.Name = db, name
	c.OnCluster = HasOnCluster(s)

	return c, true
}

// Drop describes `DROP TABLE | VIEW | DICTIONARY [IF EXISTS] [db.]name`.
type Drop struct {
	Kind     string // TABLE, VIEW or DICTIONARY
	Database string
	Name     string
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
	case kwTable, kwView, "DICTIONARY":
	default:
		return Drop{}, false
	}
	i++
	if s.Keyword(i) == kwIf && s.Keyword(i+1) == kwExists {
		d.IfExists = true
		i += 2
	}
	db, name, ok := objectName(s, i)
	if !ok {
		return Drop{}, false
	}
	d.Database, d.Name = db, name

	return d, true
}

// AlterAction is one comma-separated action of an ALTER TABLE statement that adds or
// drops a column, index or projection.
type AlterAction struct {
	Verb   string // ADD or DROP
	Target string // COLUMN, INDEX or PROJECTION
	// Guarded is true when the action has IF NOT EXISTS (ADD) or IF EXISTS (DROP).
	Guarded bool
	Line    int
}

// Alter describes an `ALTER TABLE [db.]name ...` statement.
type Alter struct {
	Database string
	Name     string
	Actions  []AlterAction // only ADD / DROP of COLUMN, INDEX, PROJECTION
	Line     int
}

// ParseAlter recognizes ALTER TABLE and lists its ADD / DROP COLUMN | INDEX | PROJECTION
// actions.
func ParseAlter(s Statement) (Alter, bool) {
	if s.Keyword(0) != "ALTER" || s.Keyword(1) != kwTable {
		return Alter{}, false
	}
	db, name, ok := objectName(s, 2)
	if !ok {
		return Alter{}, false
	}
	a := Alter{Database: db, Name: name, Line: s.Line}

	start := 0
	depth := 0
	for i, t := range s.Tokens {
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		case t.Is(",") && depth == 0:
			a.addAction(s, start, i)
			start = i + 1
		}
	}
	a.addAction(s, start, len(s.Tokens))

	return a, true
}

// addAction inspects tokens [from, to) for `ADD|DROP COLUMN|INDEX|PROJECTION`.
func (a *Alter) addAction(s Statement, from, to int) {
	for i := from; i < to-1; i++ {
		verb := s.Keyword(i)
		if verb != "ADD" && verb != kwDrop {
			continue
		}
		target := s.Keyword(i + 1)
		if target != "COLUMN" && target != "INDEX" && target != "PROJECTION" {
			continue
		}
		act := AlterAction{Verb: verb, Target: target, Line: s.Tokens[i].Line}
		if verb == "ADD" {
			act.Guarded = s.Keyword(i+2) == kwIf && s.Keyword(i+3) == kwNot && s.Keyword(i+4) == kwExists
		} else {
			act.Guarded = s.Keyword(i+2) == kwIf && s.Keyword(i+3) == kwExists
		}
		a.Actions = append(a.Actions, act)

		return
	}
}

// IsDDL reports whether the statement is DDL that accepts ON CLUSTER.
func IsDDL(s Statement) bool {
	switch s.Keyword(0) {
	case kwCreate, "ALTER", kwDrop, "RENAME", "TRUNCATE", "EXCHANGE", "ATTACH", "DETACH":
		return true
	default:
		return false
	}
}

// HasOnCluster reports whether `ON CLUSTER` appears in the statement header: at
// parenthesis depth 0, before the first `AS` or `(` at depth 0.
func HasOnCluster(s Statement) bool {
	for i := range len(s.Tokens) - 1 {
		t := s.Tokens[i]
		if t.Is("(") || t.Is("AS") {
			return false
		}
		if t.Is("ON") && s.Tokens[i+1].Is("CLUSTER") {
			return true
		}
	}

	return false
}

// objectName reads `name` or `db.name` (quoted or not) at token i.
func objectName(s Statement, i int) (string, string, bool) {
	first, ok := nameAt(s, i)
	if !ok {
		return "", "", false
	}
	if i+2 < len(s.Tokens) && s.Tokens[i+1].Is(".") {
		if second, ok := nameAt(s, i+2); ok {
			return first, second, true
		}
	}

	return "", first, true
}

func nameAt(s Statement, i int) (string, bool) {
	if i >= len(s.Tokens) {
		return "", false
	}
	t := s.Tokens[i]
	if t.Kind != Word && t.Kind != Ident {
		return "", false
	}

	return t.Value, true
}

// Source is what the source of a CREATE statement tells about the object: its kind
// (table, view, mv, rmv, dict, as docs/DESIGN.md "Kinds and policies" names them) and
// its engine as system.tables would show it. The server tells both after install;
// before it (validate, the order of a scratch install) the source is all there is.
func Source(c Create, text string) (string, string) {
	switch c.Kind {
	case View:
		return "view", "View"
	case Dictionary:
		return "dict", "Dictionary"
	case MaterializedView:
		if ScanRefs(text).Refresh {
			return "rmv", "MaterializedView"
		}

		return "mv", "MaterializedView"
	default:
		return "table", ScanRefs(text).Engine
	}
}

// Writes reports whether a statement writes data: an INSERT, or a CREATE that fills
// its object (POPULATE, a refreshable view, CREATE TABLE … AS SELECT).
func Writes(s Statement) bool {
	switch s.Keyword(0) {
	case "INSERT":
		return true
	case kwCreate:
	default:
		return false
	}
	c, ok := ParseCreate(s)
	if !ok {
		return false
	}
	depth := 0
	for i, t := range s.Tokens {
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		case depth > 0:
		case t.Is("POPULATE"), t.Is("REFRESH") && c.Kind == MaterializedView:
			return true
		case c.Kind == Table && t.Is("AS") && i+1 < len(s.Tokens) &&
			(s.Tokens[i+1].Is("SELECT") || s.Tokens[i+1].Is("WITH")):
			return true
		}
	}

	return false
}
