package sqlfile

import (
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
)

// Script is a SQL file as an install ran it, placeholders not expanded: a schema file,
// the Up section of a migration.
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

// Placed returns the statements of the history whose placeholders schema refresh puts
// back by position (ddl.TemplateAll), in the order they ran: the definition and the
// ALTERs that change it (Altered). It refuses, with the statement and the reason, a
// placeholder it cannot place: in a definition that is no full CREATE (CREATE … AS,
// REPLACE TABLE, ATTACH: the server's DDL has no statement to align with), or in an
// ALTER command other than those of slotCommands. Without a placeholder it returns
// none.
func (o *Origin) Placed(scripts []Script, isVar func(envsub.Placeholder) bool) ([]string, Located, string) {
	has := func(l Located) bool { return slices.ContainsFunc(envsub.Scan(l.Source(scripts)), isVar) }
	stmts := []string{o.Definition.Source(scripts)}
	templated := has(o.Definition)
	if templated && !o.Full {
		return nil, o.Definition, "it is defined by " + o.Definition.Keyword(0) + " without a full definition"
	}
	for _, l := range o.Altered {
		if !has(l) {
			stmts = append(stmts, l.Source(scripts))

			continue
		}
		templated = true
		if cmd := unplaced(l.Statement, scripts[l.Script].Raw, isVar); cmd != "" {
			return nil, l, "ALTER … " + cmd + " has a placeholder: schema refresh places those of MODIFY SETTING, " +
				"MODIFY QUERY, ADD COLUMN, MODIFY COLUMN, MODIFY TTL and MODIFY COMMENT"
		}
		stmts = append(stmts, l.Source(scripts))
	}
	if !templated {
		return nil, Located{}, ""
	}

	return stmts, Located{}, ""
}

// slotCommands are the commands of ALTER TABLE whose placeholders schema refresh puts
// back by position.
var slotCommands = map[[2]string]bool{
	{"MODIFY", "SETTING"}: true, {"MODIFY", "QUERY"}: true, {"ADD", "COLUMN"}: true, {"MODIFY", "COLUMN"}: true,
	{"MODIFY", "TTL"}: true, {"MODIFY", "COMMENT"}: true,
}

// unplaced returns the first command of ALTER TABLE st (of the script raw) with a
// placeholder isVar accepts that is not one of slotCommands, as "VERB TARGET"; "" when
// there is none.
func unplaced(st Statement, raw string, isVar func(envsub.Placeholder) bool) string {
	_, body, ok := alterHeader(st)
	if !ok {
		return ""
	}
	for _, cmd := range alterCommands(st, body) {
		from, to := cmd[0], cmd[1]
		if from >= to || !slices.ContainsFunc(envsub.Scan(raw[st.Tokens[from].Off:st.Tokens[to-1].End]), isVar) {
			continue
		}
		if verb := [2]string{st.Keyword(from), st.Keyword(from + 1)}; !slotCommands[verb] {
			return verb[0] + " " + verb[1]
		}
	}

	return ""
}

// Source is the text of the statement in its script, from its first token to its last
// (comments inside it kept).
func (l Located) Source(scripts []Script) string {
	if len(l.Tokens) == 0 {
		return ""
	}

	return scripts[l.Script].Raw[l.Tokens[0].Off:l.Tokens[len(l.Tokens)-1].End]
}

// Trace is what History follows through the scripts.
type Trace struct {
	// Origins are the origins of the objects that exist at the end, by name.
	Origins map[string]*Origin
	// Gone are the names a statement dropped, detached or renamed away and nothing
	// created again, with that statement.
	Gone map[string]Located
}

// History follows the objects through the statements of scripts in the order they ran
// (Trace). It is lexical: a CREATE … IF NOT EXISTS of an existing object is skipped,
// DROP (of one name or several) and DETACH remove, RENAME and EXCHANGE move, ALTER TABLE
// records a change; REPLACE TABLE and ATTACH make an object whose definition the
// statement does not tell (Origin.Full false: it comes from the server, never from a
// definition before it); statements it does not know leave the objects alone. A
// database qualifier is ignored (one database per project).
func History(scripts []Script) *Trace {
	h := &Trace{Origins: map[string]*Origin{}, Gone: map[string]Located{}}
	for i, sc := range scripts {
		for _, st := range Statements(sc.Raw) {
			if st.Section == Up {
				h.statement(Located{Script: i, Statement: st})
			}
		}
	}

	return h
}

// set makes name the object of origin o (nil: no object, l removed it).
func (h *Trace) set(name string, o *Origin, l Located) {
	if o == nil {
		delete(h.Origins, name)
		h.Gone[name] = l

		return
	}
	h.Origins[name] = o
	delete(h.Gone, name)
}

func (h *Trace) statement(l Located) {
	st := l.Statement
	switch st.Keyword(0) {
	case kwCreate:
		if c, ok := ParseCreate(st); ok && (!c.IfNotExists || c.OrReplace || h.Origins[c.Name] == nil) {
			h.set(c.Name, &Origin{Definition: l, Create: c, Full: !createsAs(st, c)}, l)
		}
	case kwReplace, kwAttach:
		for _, n := range Changes(st) {
			h.set(n.Name, &Origin{Definition: l}, l)
		}
	case kwDrop:
		if d, ok := ParseDrop(st); ok {
			for _, n := range d.Names {
				h.set(n.Name, nil, l)
			}
		}
	case kwDetach:
		for _, n := range Changes(st) {
			h.set(n.Name, nil, l)
		}
	case kwRename:
		h.rename(l)
	case kwExchange:
		if a, b, ok := exchange(st); ok {
			oa, ob := h.Origins[a], h.Origins[b]
			h.moved(a, ob, l)
			h.moved(b, oa, l)
		}
	case kwAlter:
		if name, defines, ok := alterOf(st); ok && h.Origins[name] != nil {
			o := h.Origins[name]
			o.Changes = append(o.Changes, l)
			if defines {
				o.Altered = append(o.Altered, l)
			}
		}
	}
}

// rename moves the objects of RENAME TABLE | DICTIONARY a TO b[, …].
func (h *Trace) rename(l Located) {
	for _, p := range renames(l.Statement) {
		if o := h.Origins[p[0]]; o != nil {
			h.set(p[0], nil, l)
			h.moved(p[1], o, l)
		}
	}
}

// moved records that l gave the object o the name (nil: the name is free).
func (h *Trace) moved(name string, o *Origin, l Located) {
	h.set(name, o, l)
	if o != nil {
		o.Renamed = true
		o.Changes = append(o.Changes, l)
	}
}

// createsAs reports whether a CREATE takes its columns from elsewhere: AS at depth 0
// after the name of a table (AS other, AS table_function(…), AS SELECT), or a view of
// another object (CREATE VIEW v AS other is not valid; views always have a query).
func createsAs(st Statement, c Create) bool {
	if c.Kind != Table {
		return false
	}
	for _, t := range topLevel(st.Tokens) {
		if t.Off >= c.End && t.Is("AS") {
			return true
		}
	}

	return false
}

// RenamedTables returns the pairs [from, to] of RENAME TABLE a TO b[, c TO d]; nil for
// another statement.
func RenamedTables(st Statement) [][2]string {
	if st.Keyword(0) != kwRename || (st.Keyword(1) != kwTable && st.Keyword(1) != kwTables) {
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
	name, i, ok := alterHeader(st)
	if !ok {
		return "", false, false
	}
	defines := false
	for _, cmd := range alterCommands(st, i) {
		defines = defines || definesCommand(st, cmd[0])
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
