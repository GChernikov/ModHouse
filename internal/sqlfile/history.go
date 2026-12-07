package sqlfile

import (
	"maps"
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
// refresh"): the statement that defined it last, what changed it after, and what the
// statements wrote at each place of the object.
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
	// Places are the places of the object (Places) by address, as the statement that
	// wrote each last wrote its value: a placeholder or a plain value. A place a statement
	// removed (RESET SETTING, REMOVE TTL) is absent.
	Places map[string]Written
	// Reset are the settings a RESET SETTING removed after Definition.
	Reset map[string]bool
	// Copied are the places of the object a CREATE … AS or REPLACE TABLE … AS copied, as
	// they were then, with what that object copied itself (a chain of copies).
	Copied map[string]Written
	// CopiesUnknown is set when the object copies one the history does not follow (no
	// definition seen), or a copy of such an object: its placeholders cannot be known.
	CopiesUnknown bool
	// StaleTTL is a RENAME COLUMN of a column the TTL of Places names, after the
	// statement that wrote that TTL: the server rewrites its TTL, the written text does not
	// follow.
	StaleTTL *Located
}

// Written is the value a statement wrote at a place of an object.
type Written struct {
	Text string // as written, placeholders not expanded
	At   Located
}

// Verbatim reports whether the definition statement is the object: a full CREATE
// changed by nothing but its name.
func (o *Origin) Verbatim() bool { return o.Full && len(o.Altered) == 0 }

// Placeholders returns the texts of the places whose value has a placeholder that isVar
// accepts, by address: what schema refresh writes back at each place.
func (o *Origin) Placeholders(isVar func(envsub.Placeholder) bool) map[string]string {
	out := make(map[string]string)
	for a, w := range o.Places {
		if slices.ContainsFunc(envsub.Scan(w.Text), isVar) {
			out[a] = w.Text
		}
	}

	return out
}

// HasPlaceholder reports whether a statement of the history (Definition, Changes) has a
// placeholder that isVar accepts, and returns the first one.
func (o *Origin) HasPlaceholder(scripts []Script, isVar func(envsub.Placeholder) bool) (Located, bool) {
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

// Trace is what History follows through the scripts.
type Trace struct {
	// Err is set by the experimental AST history backend; refresh must fail closed.
	Err error
	// Origins are the origins of the objects that exist at the end, by name.
	Origins map[string]*Origin
	// Gone are the names a statement dropped, detached or renamed away and nothing
	// created again, with that statement.
	Gone map[string]Located
	// detached are the origins of the objects DETACH removed, by name: an ATTACH of the
	// name without a definition brings the object back as it was.
	detached map[string]*Origin
}

// History follows the objects through the statements of scripts in the order they ran
// (Trace). It is lexical: a CREATE … IF NOT EXISTS of an existing object is skipped,
// DROP (of one name or several) and DETACH remove, RENAME and EXCHANGE move, ALTER TABLE
// records a change; REPLACE TABLE and ATTACH make an object whose definition the
// statement does not tell (Origin.Full false: it comes from the server, never from a
// definition before it); statements it does not know leave the objects alone. A
// database qualifier is ignored (one database per project).
func History(scripts []Script) *Trace {
	h := &Trace{Origins: map[string]*Origin{}, Gone: map[string]Located{}, detached: map[string]*Origin{}}
	for i, sc := range scripts {
		for _, st := range Statements(sc.Raw) {
			if st.Section == Up {
				h.statement(Located{Script: i, Statement: st}, sc.Raw)
				if h.Err != nil { return h }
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

func (h *Trace) statement(l Located, raw string) {
	st := l.Statement
	switch st.Keyword(0) {
	case kwCreate:
		if c, ok := ParseCreate(st); ok && (!c.IfNotExists || c.OrReplace || h.Origins[c.Name] == nil) {
			h.set(c.Name, h.created(l, c, raw), l)
		}
	case kwReplace, kwAttach:
		h.attached(l)
	case kwDrop:
		if d, ok := ParseDrop(st); ok {
			for _, n := range d.Names {
				h.set(n.Name, nil, l)
			}
		}
	case kwDetach:
		h.detach(l)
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
			if err := historyWrites(o,l,raw,false); err != nil { h.Err=err }
		}
	}
}

// attached records a REPLACE TABLE or an ATTACH: an object whose definition the statement
// does not tell, or for an ATTACH of a name alone, the object DETACH removed.
func (h *Trace) attached(l Located) {
	for _, n := range Changes(l.Statement) {
		if o := h.detached[n.Name]; o != nil && l.Keyword(0) == kwAttach && !defines(l.Statement) {
			h.set(n.Name, o, l)

			continue
		}
		o := &Origin{Definition: l}
		if _, _, last, ok := objectNameAt(l.Statement, 2); ok && l.Keyword(0) == kwReplace {
			h.copies(o, asSource(l.Statement, l.Tokens[last].End)) // REPLACE TABLE name …
		}
		h.set(n.Name, o, l)
	}
}

// detach records a DETACH: the object is gone, and kept for an ATTACH of its name.
func (h *Trace) detach(l Located) {
	for _, n := range Changes(l.Statement) {
		h.detached[n.Name] = h.Origins[n.Name]
		h.set(n.Name, nil, l)
	}
}

// created returns the origin of the object a CREATE c defines: its places as the
// statement writes them, and for a CREATE … AS the places of the object it copies.
func (h *Trace) created(l Located, c Create, raw string) *Origin {
	o := &Origin{Definition: l, Create: c, Full: !createsAs(l.Statement, c), Places: map[string]Written{}}
	if err := historyWrites(o,l,raw,true); err != nil { h.Err=err }
	if !o.Full {
		h.copies(o, asSource(l.Statement, c.End))
	}

	return o
}

// copies records that o copies the object named src (CREATE … AS src, REPLACE TABLE … AS
// src): the places of src and what src copied itself; an object the history does not
// follow, or a copy of one, makes o a copy of an unknown source. "" (AS SELECT, a table
// function) copies nothing.
func (h *Trace) copies(o *Origin, src string) {
	if src == "" {
		return
	}
	from := h.Origins[src]
	if from == nil {
		o.CopiesUnknown = true

		return
	}
	o.Copied = maps.Clone(from.Copied)
	if o.Copied == nil {
		o.Copied = map[string]Written{}
	}
	maps.Copy(o.Copied, from.Places)
	o.CopiesUnknown = from.CopiesUnknown
}

// alter records what the commands of an ALTER TABLE write at the places of o: MODIFY
// SETTING and MODIFY TTL their values, RESET SETTING and REMOVE TTL the absence; a RENAME
// COLUMN of a column its TTL names makes that TTL stale.
func (o *Origin) alter(l Located, raw string) {
	if o.Places == nil {
		o.Places = map[string]Written{}
	}
	places := Places(l.Statement)
	for _, c := range Commands(l.Statement) {
		o.write(l, raw, places, c)
		o.remove(l, c)
	}
}

// write records the places of the command c of the ALTER at l that it writes.
func (o *Origin) write(l Located, raw string, places []Place, c [2]int) {
	from, to := l.Tokens[c[0]].Off, l.Tokens[c[1]-1].End
	for _, p := range places {
		if p.Off < from || p.End > to || p.Address == "on_cluster" {
			continue
		}
		o.Places[p.Address] = Written{Text: raw[p.Off:p.End], At: l}
		if p.Address == "ttl" {
			o.StaleTTL = nil
		}
	}
}

// remove records what the command c of the ALTER at l removes or makes stale.
func (o *Origin) remove(l Located, c [2]int) {
	st := l.Statement
	switch st.Keyword(c[0]) + " " + st.Keyword(c[0]+1) {
	case "RESET SETTING":
		for _, e := range split(st.Tokens, c[0]+2, c[1]) {
			if e[1]-e[0] != 1 || !st.Tokens[e[0]].IsName() {
				continue
			}
			name := st.Tokens[e[0]].Value
			delete(o.Places, "setting."+name)
			if o.Reset == nil {
				o.Reset = map[string]bool{}
			}
			o.Reset[name] = true
		}
	case "REMOVE TTL":
		delete(o.Places, "ttl")
		o.StaleTTL = nil
	case "RENAME COLUMN":
		if w, ok := o.Places["ttl"]; ok && names(w.Text, st, c[0]+2) {
			o.StaleTTL = &l
		}
	}
}

// names reports whether the text of a TTL names the column of RENAME COLUMN [IF EXISTS]
// col TO … whose name starts at token i of st.
func names(ttl string, st Statement, i int) bool {
	if st.Keyword(i) == kwIf && st.Keyword(i+1) == kwExists {
		i += 2
	}
	if i >= len(st.Tokens) || !st.Tokens[i].IsName() {
		return false
	}
	col := st.Tokens[i].Value

	return slices.ContainsFunc(LexCode(ttl), func(t Token) bool { return t.IsName() && t.Value == col })
}

// defines reports whether an ATTACH or REPLACE writes a definition (a list of columns, an
// engine, a query): an ATTACH of a name alone brings back what DETACH removed.
func defines(st Statement) bool {
	for _, t := range topLevel(st.Tokens) {
		if t.Is("AS") || t.Is("ENGINE") || t.Is("FROM") {
			return true
		}
	}

	return slices.ContainsFunc(st.Tokens, func(t Token) bool { return t.Is("(") })
}

// asSource returns the name of the object a CREATE TABLE … AS other or REPLACE TABLE …
// AS other copies, the name of the table ending at byte after; "" for AS SELECT, a table
// function or another statement.
func asSource(st Statement, after int) string {
	for i, t := range topLevel(st.Tokens) {
		if t.Off < after || !t.Is("AS") {
			continue
		}
		if _, name, last, ok := objectNameAt(st, i+1); ok && (last+1 >= len(st.Tokens) || !st.Tokens[last+1].Is("(")) &&
			!strings.EqualFold(name, "SELECT") && !strings.EqualFold(name, "WITH") {
			return name
		}

		return ""
	}

	return ""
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
	name, _, ok := alterHeader(st)
	if !ok {
		return "", false, false
	}
	defines := false
	for _, cmd := range Commands(st) {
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

func legacyHistoryWrites(o *Origin,l Located,raw string,create bool){
 if !create {o.alter(l,raw);return}
	for _, p := range Places(l.Statement) {
		if p.Address != "on_cluster" {
			o.Places[p.Address] = Written{Text: raw[p.Off:p.End], At: l}
		}
	}
}
