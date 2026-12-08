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
	// LastAlter is the last ALTER that changes the definition (not data).
	LastAlter *Located
	// Touched records any ALTER, RENAME or EXCHANGE after Definition.
	Touched bool
	// FirstPlaceholder is the first statement with an unresolved variable.
	// Keep it even for full definitions: migration-only sources can be copied.
	FirstPlaceholder *Located
	// Places holds the current bindings by address, including inherited ones.
	// A literal write keeps its location but no text; a removed place is absent.
	Places map[string]Written
	// CreationSettings are settings of the defining CREATE that may still be
	// restored when the server omits them. MODIFY updates their text; RESET SETTING
	// removes them permanently for this definition.
	CreationSettings []Setting
	// StaleTTL is a RENAME COLUMN of a column the TTL of Places names, after the
	// statement that wrote that TTL: the server rewrites its TTL, the written text does not
	// follow.
	StaleTTL *Located
}

// Written is the value a statement wrote at a place of an object.
type Written struct {
	Text string // parameterized text as written; empty for a literal write
	At   Located
}

// Verbatim reports whether the definition statement is the object: a full CREATE
// changed by nothing but its name.
func (o *Origin) Verbatim() bool { return o.Full && o.LastAlter == nil }

// Placeholders projects the current bindings to their text for schema refresh.
// History has already filtered the variables.
func (o *Origin) Placeholders() map[string]string {
	out := make(map[string]string)
	for a, w := range o.Places {
		if w.Text != "" {
			out[a] = w.Text
		}
	}
	return out
}

// Source is the text of the statement in its script, from its first token to its last
// (comments inside it kept).
func (l Located) Source(scripts []Script) string {
	if len(l.Tokens) == 0 {
		return ""
	}

	return scripts[l.Script].Raw[l.Tokens[0].Off:l.Tokens[len(l.Tokens)-1].End]
}

// Trace records the final known state of each object name. An absent key has
// never been tracked, a nil origin was removed, and a non-nil origin exists.
type Trace map[string]*Origin

// Gone reports whether history removed a name without recreating it.
func (t Trace) Gone(name string) bool {
	o, seen := t[name]
	return seen && o == nil
}

// historyBuilder is the temporary state used only while folding scripts.
type historyBuilder struct {
	trace    Trace
	detached map[string]*Origin
	scripts  []Script
	isVar    func(envsub.Placeholder) bool
}

// History follows the objects through the statements of scripts in the order they ran
// (Trace). It is lexical: a CREATE … IF NOT EXISTS of an existing object is skipped,
// DROP (of one name or several) and DETACH remove, RENAME and EXCHANGE move, ALTER TABLE
// records a change; REPLACE TABLE and ATTACH make an object whose definition the
// statement does not tell (Origin.Full false: it comes from the server, never from a
// definition before it); statements it does not know leave the objects alone. A
// database qualifier is ignored (one database per project). isVar selects the variables
// that make an incomplete definition unsafe; nil accepts every placeholder.
func History(scripts []Script, isVar func(envsub.Placeholder) bool) Trace {
	if isVar == nil {
		isVar = func(envsub.Placeholder) bool { return true }
	}
	h := &historyBuilder{
		trace: make(Trace), detached: map[string]*Origin{},
		scripts: scripts, isVar: isVar,
	}
	for i, sc := range scripts {
		for _, st := range Statements(sc.Raw) {
			if st.Section == Up {
				h.statement(Located{Script: i, Statement: st}, sc.Raw)
			}
		}
	}

	return h.trace
}

// rememberPlaceholder tracks unsupported DDL bindings even in migration-only
// modules. Supported ALTER bindings are tracked by address, not by this marker.
func (h *historyBuilder) rememberPlaceholder(o *Origin, l Located) {
	if o.FirstPlaceholder != nil {
		return
	}
	if len(Misplaced(l.Statement, h.isVar)) > 0 ||
		(!o.Full && l.Keyword(0) != kwAlter && slices.ContainsFunc(envsub.Scan(l.Source(h.scripts)), h.isVar)) {
		o.FirstPlaceholder = &l
	}
}

func (h *historyBuilder) statement(l Located, raw string) {
	st := l.Statement
	switch st.Keyword(0) {
	case kwCreate:
		if c, ok := ParseCreate(st); ok && (!c.IfNotExists || c.OrReplace || h.trace[c.Name] == nil) {
			h.trace[c.Name] = h.created(l, c, raw)
			delete(h.detached, c.Name)
		}
	case kwReplace, kwAttach:
		h.attached(l)
	case kwDrop:
		if d, ok := ParseDrop(st); ok {
			for _, n := range d.Names {
				// DROP IF EXISTS of a detached table does not drop its metadata.
				if d.IfExists && h.detached[n.Name] != nil {
					continue
				}
				h.trace[n.Name] = nil
				delete(h.detached, n.Name)
			}
		}
	case kwDetach:
		h.detach(l)
	case kwRename:
		h.rename(l)
	case kwExchange:
		if a, b, ok := exchange(st); ok {
			oa, ob := h.trace[a], h.trace[b]
			h.moved(a, ob, l)
			h.moved(b, oa, l)
		}
	case kwAlter:
		if name, _, ok := alterHeader(st); ok && h.trace[name] != nil {
			o := h.trace[name]
			o.Touched = true
			h.rememberPlaceholder(o, l)
			h.alter(o, l, raw)
		}
	}
}

// attached records a REPLACE TABLE or an ATTACH: an object whose definition the statement
// does not tell, or for an ATTACH of a name alone, the object DETACH removed.
func (h *historyBuilder) attached(l Located) {
	for _, n := range Changes(l.Statement) {
		if l.Keyword(0) == kwAttach && h.trace[n.Name] != nil && l.Keyword(2) == kwIf {
			continue // ATTACH IF NOT EXISTS of a live object, also with a definition
		}
		if l.Keyword(0) == kwAttach && !defines(l.Statement) {
			if o := h.detached[n.Name]; o != nil {
				h.trace[n.Name] = o
				delete(h.detached, n.Name)
				continue
			}
		}
		o := &Origin{Definition: l}
		h.rememberPlaceholder(o, l)
		if _, _, last, ok := objectNameAt(l.Statement, 2); ok && l.Keyword(0) == kwReplace {
			h.copies(o, asSource(l.Statement, l.Tokens[last].End), true) // REPLACE TABLE name …
		}
		h.trace[n.Name] = o
		delete(h.detached, n.Name)
	}
}

// detach records a DETACH: the object is gone, and kept for an ATTACH of its name.
func (h *historyBuilder) detach(l Located) {
	for _, n := range Changes(l.Statement) {
		if o := h.trace[n.Name]; o != nil {
			h.detached[n.Name] = o
		}
		h.trace[n.Name] = nil
	}
}

// created returns the origin of the object a CREATE c defines: its places as the
// statement writes them, and for a CREATE … AS the places of the object it copies.
func (h *historyBuilder) created(l Located, c Create, raw string) *Origin {
	o := &Origin{
		Definition: l, Create: c, Full: !createsAs(l.Statement, c), Places: map[string]Written{},
		CreationSettings: TableSettings(l.Statement),
	}
	h.rememberPlaceholder(o, l)
	if !o.Full {
		h.copies(o, asSource(l.Statement, c.End), EngineOf(l.Statement) == "")
	}
	for _, p := range Places(l.Statement) {
		if p.Address != "on_cluster" && !strings.HasPrefix(p.Address, "setting.") {
			h.writePlace(o, p.Address, raw[p.Off:p.End], l)
		}
	}
	if c.Kind == Table {
		for _, r := range storageClauses(l.Statement, c.End) {
			if l.Keyword(r[0]) == kwSettings {
				h.settingWrites(o, l, raw, r[0]+1, r[1])
			}
		}
	}

	return o
}

// copies snapshots the parameterized addresses of src, including those inherited
// through a chain of copies. A locally written value overrides an inherited address.
// A source outside this history contributes no known bindings: import its actual
// server definition. AS SELECT and table functions copy no bindings.
func (h *historyBuilder) copies(o *Origin, src Name, storage bool) {
	if src.Name == "" {
		return
	}
	// Only an unqualified name or the project's database variable names a
	// source in this trace. A literal database qualifier may name an external
	// table even when a local table has the same name.
	if src.Database != "" {
		vars := envsub.Scan(src.Database)
		if len(vars) != 1 || !vars[0].Valid || vars[0].Text() != src.Database || h.isVar(vars[0]) {
			return
		}
	}
	from := h.trace[src.Name]
	if from == nil {
		return
	}
	// A later copy cannot make an unresolved definition safe by hiding its
	// origin, for example when the intermediate object is then dropped.
	if o.FirstPlaceholder == nil {
		o.FirstPlaceholder = from.FirstPlaceholder
		if o.FirstPlaceholder == nil && storage && from.Create.Kind != Table && len(from.Placeholders()) != 0 {
			o.FirstPlaceholder = &from.Definition
		}
	}
	if !storage {
		return // the columns can still carry unresolved bindings, but not storage
	}
	for address, w := range from.Places {
		if w.Text == "" {
			continue
		}
		if o.Places == nil {
			o.Places = make(map[string]Written)
		}
		o.Places[address] = w
		if address == "ttl" {
			o.StaleTTL = from.StaleTTL
		}
	}
}

// alter records what the commands of an ALTER TABLE write at the places of o: MODIFY
// SETTING and MODIFY TTL their values, RESET SETTING and REMOVE TTL the absence; a RENAME
// COLUMN of a column its TTL names makes that TTL stale. The same traversal records
// whether the ALTER changed the definition (rather than only data).
func (h *historyBuilder) alter(o *Origin, l Located, raw string) {
	if o.Places == nil {
		o.Places = map[string]Written{}
	}
	places := Places(l.Statement)
	for _, c := range Commands(l.Statement) {
		if definesCommand(l.Statement, c[0]) {
			o.LastAlter = &l
		}
		if l.Keyword(c[0]) == "MODIFY" && l.Keyword(c[0]+1) == "SETTING" {
			h.settingWrites(o, l, raw, c[0]+2, c[1])
			continue
		}
		h.write(o, l, raw, places, c)
		o.remove(l, c)
	}
}

// settingWrites follows assignments in order, even when the value has no
// parameterizable place. A later literal clears a previous binding.
func (h *historyBuilder) settingWrites(o *Origin, l Located, raw string, from, to int) {
	for _, e := range settingEntries(l.Tokens, from, to) {
		p, ok := settingPlace(l.Tokens, e)
		value := ""
		if ok {
			value = raw[p.Off:p.End]
		}
		h.writePlace(o, p.Address, value, l)
		// If the server omits this setting, do not restore its old CREATE value.
		name := l.Tokens[e[0]].Value
		for i := range o.CreationSettings {
			if o.CreationSettings[i].Name == name {
				o.CreationSettings[i].Text = raw[l.Tokens[e[0]].Off:l.Tokens[e[1]-1].End]
			}
		}
	}
}

// write records the places of the command c of the ALTER at l that it writes.
func (h *historyBuilder) write(o *Origin, l Located, raw string, places []Place, c [2]int) {
	from, to := l.Tokens[c[0]].Off, l.Tokens[c[1]-1].End
	for _, p := range places {
		if p.Off < from || p.End > to || p.Address == "on_cluster" {
			continue
		}
		h.writePlace(o, p.Address, raw[p.Off:p.End], l)
		if p.Address == "ttl" {
			o.StaleTTL = nil
		}
	}
}

// writePlace keeps the last writer for diagnostics, but retains text only for
// a binding. A literal overrides any inherited binding at the same address.
func (h *historyBuilder) writePlace(o *Origin, address, text string, l Located) {
	if !slices.ContainsFunc(envsub.Scan(text), h.isVar) {
		text = ""
	}
	o.Places[address] = Written{Text: text, At: l}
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
			o.CreationSettings = slices.DeleteFunc(o.CreationSettings, func(s Setting) bool { return s.Name == name })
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

// asSource returns the qualified name whose structure is inherited by CREATE TABLE … AS
// other or REPLACE TABLE … AS other. An explicit ENGINE supplies its own storage,
// but the source columns may still contain unresolved bindings.
// AS SELECT and table functions also return an empty Name.
func asSource(st Statement, after int) Name {
	for i, t := range topLevel(st.Tokens) {
		if t.Off < after || !t.Is("AS") {
			continue
		}
		if db, name, last, ok := objectNameAt(st, i+1); ok &&
			(last+1 >= len(st.Tokens) || !st.Tokens[last+1].Is("(")) &&
			!strings.EqualFold(name, "SELECT") && !strings.EqualFold(name, "WITH") {
			return Name{Database: db, Name: name}
		}
		return Name{}
	}
	return Name{}
}

// rename moves the objects of RENAME TABLE | DICTIONARY a TO b[, …].
func (h *historyBuilder) rename(l Located) {
	for _, p := range renames(l.Statement) {
		if o := h.trace[p[0]]; o != nil {
			h.trace[p[0]] = nil
			h.moved(p[1], o, l)
		}
	}
}

// moved records that l gave the object o the name (nil: the name is free).
func (h *historyBuilder) moved(name string, o *Origin, l Located) {
	h.trace[name] = o
	if o != nil {
		o.Renamed = true
		o.Touched = true
		h.rememberPlaceholder(o, l)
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

// renames projects the shared qualified-name parser onto the project database.
func renames(st Statement) [][2]string {
	if k := st.Keyword(1); k != kwTable && k != kwDict && k != kwTables && k != "DICTIONARIES" {
		return nil
	}
	names := namePairs(st)
	var out [][2]string
	for i := 0; i+1 < len(names); i += 2 {
		out = append(out, [2]string{names[i].Name, names[i+1].Name})
	}
	return out
}

// exchange returns the first pair of an EXCHANGE TABLES or DICTIONARIES.
func exchange(st Statement) (string, string, bool) {
	if k := st.Keyword(1); k != kwTables && k != "DICTIONARIES" {
		return "", "", false
	}
	names := namePairs(st)
	if len(names) < 2 {
		return "", "", false
	}
	return names[0].Name, names[1].Name, true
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
