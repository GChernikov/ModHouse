package sqlfile

import (
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
)

// Script is a SQL file as an install ran it, placeholders not expanded: a schema file,
// the Up section of a migration or a repeatable.
type Script struct {
	Module string
	Path   string
	Raw    string
	// Schema is set for a schema file: its CREATE is the whole file.
	Schema bool
}

// Located is a statement of a script.
type Located struct {
	Script int // index in the scripts given to History
	Statement
}

// Origin is where the definition of an object comes from (docs/DESIGN.md, "Schema
// refresh"): the statement that defined it last and what changed it after.
type Origin struct {
	// Definition is the last CREATE of the object (under its name at that time).
	Definition Located
	Create     Create
	// Full is false for a CREATE … AS other and a CREATE TABLE … AS SELECT, whose
	// columns the statement does not write.
	Full bool
	// Renamed is set when RENAME or EXCHANGE gave the object its name after Definition.
	Renamed bool
	// Altered are the ALTER statements after Definition that change the definition
	// (not mutations nor partition operations).
	Altered []Located
	// Changes are the statements after Definition that touched the object: ALTER,
	// RENAME, EXCHANGE.
	Changes []Located
}

// Verbatim reports whether the definition statement is the object: a full CREATE
// changed by nothing but its name.
func (o *Origin) Verbatim() bool { return o.Full && len(o.Altered) == 0 }

// Templated returns the first statement of the history (Definition, Changes) with a
// placeholder that isVar accepts, and whether there is one.
func (o *Origin) Templated(scripts []Script, isVar func(envsub.Placeholder) bool) (Located, bool) {
	for _, l := range append([]Located{o.Definition}, o.Changes...) {
		if slices.ContainsFunc(envsub.Scan(l.Source(scripts)), isVar) {
			return l, true
		}
	}

	return Located{}, false
}

// Source is the text of the statement in its script, from its first token to its last
// (comments inside it kept).
func (l Located) Source(scripts []Script) string {
	if len(l.Tokens) == 0 {
		return ""
	}

	return scripts[l.Script].Raw[l.Tokens[0].Off:l.Tokens[len(l.Tokens)-1].End]
}

// History follows the objects through the statements of scripts in the order they ran
// and returns the origin of every object that exists at the end, by name. It is
// lexical: a CREATE … IF NOT EXISTS of an existing object is skipped, DROP removes,
// RENAME and EXCHANGE move, ALTER TABLE records a change; statements it does not know
// leave the objects alone. A database qualifier is ignored (one database per project).
func History(scripts []Script) map[string]*Origin {
	h := history{}
	for i, sc := range scripts {
		for _, st := range Statements(sc.Raw) {
			if st.Section == Up {
				h.statement(Located{Script: i, Statement: st})
			}
		}
	}

	return h
}

type history map[string]*Origin

func (h history) statement(l Located) {
	st := l.Statement
	switch st.Keyword(0) {
	case kwCreate:
		if c, ok := ParseCreate(st); ok && (!c.IfNotExists || c.OrReplace || h[c.Name] == nil) {
			h[c.Name] = &Origin{Definition: l, Create: c, Full: !createsAs(st, c)}
		}
	case kwDrop:
		if d, ok := ParseDrop(st); ok {
			delete(h, d.Name)
		}
	case "RENAME":
		for _, p := range renames(st) {
			if o := h[p[0]]; o != nil {
				delete(h, p[0])
				o.Renamed = true
				o.Changes = append(o.Changes, l)
				h[p[1]] = o
			}
		}
	case "EXCHANGE":
		if a, b, ok := exchange(st); ok {
			h[a], h[b] = h[b], h[a]
			h.moved(a, l)
			h.moved(b, l)
		}
	case "ALTER":
		if name, defines, ok := alterOf(st); ok && h[name] != nil {
			o := h[name]
			o.Changes = append(o.Changes, l)
			if defines {
				o.Altered = append(o.Altered, l)
			}
		}
	}
}

// moved records that l gave an object its name (none: the name is free).
func (h history) moved(name string, l Located) {
	o := h[name]
	if o == nil {
		delete(h, name)

		return
	}
	o.Renamed = true
	o.Changes = append(o.Changes, l)
}

// createsAs reports whether a CREATE takes its columns from elsewhere: AS at depth 0
// after the name of a table (AS other, AS table_function(…), AS SELECT), or a view of
// another object (CREATE VIEW v AS other is not valid; views always have a query).
func createsAs(st Statement, c Create) bool {
	if c.Kind != Table {
		return false
	}
	depth := 0
	for _, t := range st.Tokens {
		switch {
		case t.Off < c.End:
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		case depth == 0 && t.Is("AS"):
			return true
		}
	}

	return false
}

// RenamedTables returns the pairs [from, to] of RENAME TABLE a TO b[, c TO d]; nil for
// another statement.
func RenamedTables(st Statement) [][2]string {
	if st.Keyword(0) != "RENAME" || (st.Keyword(1) != kwTable && st.Keyword(1) != kwTables) {
		return nil
	}

	return renames(st)
}

// renames returns the pairs [from, to] of RENAME TABLE | DICTIONARY a TO b[, c TO d].
func renames(st Statement) [][2]string {
	if k := st.Keyword(1); k != kwTable && k != kwDict && k != kwTables && k != "DICTIONARIES" {
		return nil
	}
	var out [][2]string
	for i := 2; i < len(st.Tokens); {
		_, from, last, ok := objectNameAt(st, i)
		if !ok || st.Keyword(last+1) != "TO" {
			return out
		}
		_, to, end, ok := objectNameAt(st, last+2)
		if !ok {
			return out
		}
		out = append(out, [2]string{from, to})
		if end+1 >= len(st.Tokens) || !st.Tokens[end+1].Is(",") {
			return out
		}
		i = end + 2
	}

	return out
}

// exchange returns the names of EXCHANGE TABLES | DICTIONARIES a AND b.
func exchange(st Statement) (string, string, bool) {
	if k := st.Keyword(1); k != kwTables && k != "DICTIONARIES" {
		return "", "", false
	}
	_, a, last, ok := objectNameAt(st, 2)
	if !ok || st.Keyword(last+1) != "AND" {
		return "", "", false
	}
	_, b, _, ok := objectNameAt(st, last+2)

	return a, b, ok
}

// alterOf returns the object of ALTER TABLE [IF EXISTS] [db.]name and whether one of its
// commands changes the definition: any command but a mutation (DELETE, UPDATE) or an
// operation on parts and partitions, whose data changes and definition does not.
func alterOf(st Statement) (string, bool, bool) {
	if st.Keyword(1) != kwTable {
		return "", false, false
	}
	i := 2
	if st.Keyword(i) == kwIf && st.Keyword(i+1) == kwExists {
		i += 2
	}
	_, name, last, ok := objectNameAt(st, i)
	if !ok {
		return "", false, false
	}
	i = last + 1
	if st.Keyword(i) == "ON" && st.Keyword(i+1) == "CLUSTER" {
		i += 3
	}
	defines, depth, start := false, 0, i
	for j := i; j <= len(st.Tokens); j++ {
		switch {
		case j == len(st.Tokens), st.Tokens[j].Is(",") && depth == 0:
			defines = defines || definesCommand(st, start)
			start = j + 1
		case st.Tokens[j].Is("("):
			depth++
		case st.Tokens[j].Is(")"):
			depth--
		}
	}

	return name, defines, true
}

// dataCommands are the first words of the ALTER commands that leave the definition
// alone.
var dataCommands = map[string]bool{
	"DELETE": true, "UPDATE": true, "DETACH": true, "ATTACH": true, "FREEZE": true, "UNFREEZE": true,
	"MOVE": true, "FETCH": true, "MATERIALIZE": true, "CLEAR": true, "APPLY": true, "REPLACE": true,
}

func definesCommand(st Statement, i int) bool {
	w := st.Keyword(i)
	switch {
	case w == "":
		return false
	case dataCommands[w]:
		return false
	case w == kwDrop:
		next := st.Keyword(i + 1)

		return next != "PARTITION" && next != "PART" && next != "DETACHED"
	default:
		return true
	}
}

// NameEdit returns the CREATE statement text src with the object named name, without a
// database qualifier (a schema file names its object unqualified, rule
// file_object_name), and IF NOT EXISTS added where the rule idempotent_ddl needs it (any
// kind but a view, without OR REPLACE).
func NameEdit(src, name string) string {
	sts := Statements(src)
	if len(sts) == 0 {
		return src
	}
	c, ok := ParseCreate(sts[0])
	if !ok {
		return src
	}
	var last Token // the last token of [db.]name
	for _, t := range sts[0].Tokens {
		if t.End == c.End {
			last = t
		}
	}
	written := name
	switch {
	case c.Name == name && last.Kind == Ident:
		written = last.Text
	case last.Kind == Ident || !bare(name):
		written = QuoteName(name)
	}
	prefix := ""
	if c.Kind != View && !c.IfNotExists && !c.OrReplace {
		prefix = "IF NOT EXISTS "
	}

	return src[:c.Off] + prefix + written + src[c.End:]
}

// bare reports whether name can be written without quotes.
func bare(name string) bool {
	if name == "" || !isWordStart(name[0]) {
		return false
	}

	return !strings.ContainsFunc(name, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
}
