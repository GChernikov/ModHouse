package sqlfile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
)

// Place is a part of a statement where a placeholder may stand: schema refresh writes it
// back there by its address, whatever its value (docs/spec/MODULE_FORMAT.md, "Where a
// placeholder may stand").
type Place struct {
	// Address names the place in its object: setting.<name> (a setting of the table or
	// its engine), ttl (the TTL of the table), engine.<n> (the n-th argument of its
	// engine, from 0), source.<key> (a key of the SOURCE of a dictionary, lower case),
	// on_cluster (the cluster of ON CLUSTER, which is no part of the object).
	Address string
	// Off and End are the byte offsets of the value in the source of the statement.
	Off, End int
}

// engineArgs are the arguments of engines, by position from 0, that name a resource of
// an environment: the cluster of Distributed, the address, topic and group of Kafka, the
// directory of FileLog, the address and credentials of a remote source. The other arguments (a database, a table,
// a format, an expression) are the same in every environment. TestEngineArgs compares
// the names with the syntax the server documents (system.table_engines, 26.8+).
var engineArgs = map[string][]int{
	"Distributed": {0},
	"FileLog":     {0},
	"Kafka":       {0, 1, 2},
	"S3":          {0, 1, 2},
	"S3Queue":     {0, 1, 2},
	"URL":         {0},
	"HDFS":        {0},
	"MySQL":       {0, 3, 4},
	"PostgreSQL":  {0, 3, 4},
}

// EngineArgs returns the positions of the arguments of an engine that name a resource
// of an environment (engineArgs); a replicated MergeTree (Replicated…MergeTree) has its
// Keeper path and replica name, 0 and 1.
func EngineArgs(engine string) []int {
	if strings.HasPrefix(engine, "Replicated") && strings.HasSuffix(engine, "MergeTree") {
		return []int{0, 1}
	}

	return engineArgs[engine]
}

// Engines returns the engines of engineArgs, sorted.
func Engines() []string {
	out := make([]string, 0, len(engineArgs))
	for e := range engineArgs {
		out = append(out, e)
	}
	slices.Sort(out)

	return out
}

// sourceKeys are the keys of the SOURCE of a dictionary that name a resource of an
// environment.
var sourceKeys = map[string]bool{"host": true, "port": true, "user": true, "password": true, "db": true, "url": true}

// MisplacedHelp says where a placeholder may stand and what to do with one that stands
// elsewhere (Misplaced).
const MisplacedHelp = "a placeholder may stand only in the value of a setting of a table, the TTL of a table, " +
	"an argument of an engine that names a resource of the environment (a cluster, an address, a user, a password), " +
	"a key of the SOURCE of a dictionary (host, port, user, password, db, url) or as the database variable " +
	"(dump.database_var); move the value into a named collection, a dictionary or a Distributed table, or write " +
	"the value itself"

// Places returns the places of a CREATE TABLE, a CREATE DICTIONARY or an ALTER TABLE
// where a placeholder may stand (Place), in the order of the source. The clauses are
// found on the tokens, so the source may be formatted in any way: as an author wrote it
// or as the server prints it.
func Places(st Statement) []Place {
	var out []Place
	if i := onClusterAt(st); i >= 0 {
		out = append(out, Place{Address: "on_cluster", Off: st.Tokens[i].Off, End: st.Tokens[i].End})
	}
	switch st.Keyword(0) {
	case kwCreate:
		c, ok := ParseCreate(st)
		switch {
		case !ok:
		case c.Kind == Table:
			out = append(out, tablePlaces(st, c.End)...)
		case c.Kind == Dictionary:
			out = append(out, sourcePlaces(st, c.End)...)
		}
	case kwAlter:
		out = append(out, alterPlaces(st)...)
	}
	slices.SortFunc(out, func(a, b Place) int { return a.Off - b.Off })

	return out
}

// tableClauses are the words that start a clause of a CREATE TABLE after its columns.
var tableClauses = map[string]bool{
	"ENGINE": true, "PARTITION": true, "PRIMARY": true, "ORDER": true, "SAMPLE": true, "TTL": true,
	"SETTINGS": true, "COMMENT": true, "AS": true, "EMPTY": true,
}

// tablePlaces returns the places of the clauses of a CREATE TABLE after the name, which
// ends at byte after: the arguments of ENGINE, the TTL, the entries of SETTINGS. A
// clause ends where the next one starts; AS ends them (a query or another table follows,
// whose SETTINGS are not those of the table).
func tablePlaces(st Statement, after int) []Place {
	var starts []int
	for i, t := range topLevel(st.Tokens) {
		if t.Off < after || t.Kind != Word || !tableClauses[strings.ToUpper(t.Text)] {
			continue
		}
		starts = append(starts, i)
		if t.Is("AS") {
			break
		}
	}
	var out []Place
	for n, k := range starts {
		end := len(st.Tokens)
		if n+1 < len(starts) {
			end = starts[n+1]
		}
		switch strings.ToUpper(st.Tokens[k].Text) {
		case "ENGINE":
			out = append(out, enginePlaces(st.Tokens, k+1, end)...)
		case "TTL":
			if k+1 < end {
				out = append(out, Place{Address: "ttl", Off: st.Tokens[k+1].Off, End: st.Tokens[end-1].End})
			}
		case "SETTINGS":
			out = append(out, settingPlaces(st.Tokens, k+1, end)...)
		}
	}

	return out
}

// enginePlaces returns the places among the arguments of `[=] Name(args)` in
// toks[from:to] (EngineArgs).
func enginePlaces(toks []Token, from, to int) []Place {
	if from < to && toks[from].Is("=") {
		from++
	}
	if from+1 >= to || !toks[from].IsName() || !toks[from+1].Is("(") {
		return nil
	}
	positions := EngineArgs(toks[from].Value)
	var out []Place
	for n, arg := range arguments(toks, from+1) {
		if !slices.Contains(positions, n) {
			continue
		}
		if off, end, ok := valueRange(toks, arg[0], arg[1]); ok {
			out = append(out, Place{Address: "engine." + strconv.Itoa(n), Off: off, End: end})
		}
	}

	return out
}

// settingPlaces returns the entries `name = value` of a list of settings in
// toks[from:to] whose value is one literal (also a word: true, false) or one placeholder.
func settingPlaces(toks []Token, from, to int) []Place {
	var out []Place
	for _, e := range split(toks, from, to) {
		if e[1]-e[0] < 3 || !toks[e[0]].IsName() || !toks[e[0]+1].Is("=") {
			continue
		}
		off, end, ok := valueRange(toks, e[0]+2, e[1])
		if !ok && e[1]-e[0] == 3 && toks[e[0]+2].Kind == Word { // a word: true, false
			off, end, ok = toks[e[0]+2].Off, toks[e[0]+2].End, true
		}
		if ok {
			out = append(out, Place{Address: "setting." + toks[e[0]].Value, Off: off, End: end})
		}
	}

	return out
}

// sourcePlaces returns the keys of SOURCE(TYPE(key value …)) of a CREATE DICTIONARY after
// the name (sourceKeys) whose value is one literal or one placeholder; a key whose value
// is a list (headers(…)) is none.
func sourcePlaces(st Statement, after int) []Place {
	toks := st.Tokens
	for k, t := range topLevel(toks) {
		if t.Off < after || !t.Is("SOURCE") || k+3 >= len(toks) || !toks[k+1].Is("(") ||
			!toks[k+2].IsName() || !toks[k+3].Is("(") {
			continue
		}
		var out []Place
		closing := closingParen(toks, k+3)
		for i := k + 4; i < closing; {
			key := toks[i]
			switch {
			case !key.IsName() || i+1 >= closing:
				i++
			case toks[i+1].Is("("):
				i = closingParen(toks, i+1) + 1
			default:
				n := 1
				if _, p := PlaceholderAt(toks, i+1); p > 0 {
					n = p
				}
				name := strings.ToLower(key.Value)
				if off, end, ok := valueRange(toks, i+1, i+1+n); ok && sourceKeys[name] {
					out = append(out, Place{Address: "source." + name, Off: off, End: end})
				}
				i += 1 + n
			}
		}

		return out
	}

	return nil
}

// alterVerbs are the first words of the commands of an ALTER TABLE; a part between commas
// that starts otherwise continues the command before it (the next setting of MODIFY
// SETTING, the next element of MODIFY TTL).
var alterVerbs = map[string]bool{
	"ADD": true, "DROP": true, "MODIFY": true, "CLEAR": true, "COMMENT": true, "RENAME": true, "MATERIALIZE": true,
	"RESET": true, "REMOVE": true, "UPDATE": true, "DELETE": true, "FREEZE": true, "UNFREEZE": true, "ATTACH": true,
	"DETACH": true, "MOVE": true, "FETCH": true, "REPLACE": true, "APPLY": true,
}

// Commands returns the token ranges [from, to) of the commands of an ALTER TABLE: split at
// the commas outside parentheses, a part that starts with no verb (alterVerbs) joined to
// the command before it. nil for another statement.
func Commands(st Statement) [][2]int {
	if st.Keyword(0) != kwAlter {
		return nil
	}
	_, body, ok := alterHeader(st)
	if !ok {
		return nil
	}
	var out [][2]int
	for _, c := range alterCommands(st, body) {
		if len(out) > 0 && !alterVerbs[st.Keyword(c[0])] {
			out[len(out)-1][1] = c[1]

			continue
		}
		out = append(out, c)
	}

	return out
}

// alterPlaces returns the places of MODIFY SETTING (its settings) and MODIFY TTL (the TTL
// of the table) in an ALTER TABLE.
func alterPlaces(st Statement) []Place {
	var out []Place
	for _, c := range Commands(st) {
		from, to := c[0], c[1]
		if st.Keyword(from) != "MODIFY" || from+2 >= to {
			continue
		}
		switch st.Keyword(from + 1) {
		case "SETTING":
			out = append(out, settingPlaces(st.Tokens, from+2, to)...)
		case "TTL":
			out = append(out, Place{Address: "ttl", Off: st.Tokens[from+2].Off, End: st.Tokens[to-1].End})
		}
	}

	return out
}

// Misplacement is a placeholder that stands in no place of its statement (Misplaced).
type Misplacement struct {
	Name string
	Line int
}

// Misplaced returns the placeholders that isVar accepts and that stand in no place of
// the statement (Places): in a CREATE TABLE | VIEW | MATERIALIZED VIEW | DICTIONARY
// (a CREATE … AS has no place after AS), in the commands of an ALTER TABLE that change
// the definition (not a mutation nor an operation on parts), and anywhere in a REPLACE
// TABLE or an ATTACH, whose object refresh takes from the server. Another statement
// (data, access) has none: what it writes is no part of the schema.
func Misplaced(st Statement, isVar func(envsub.Placeholder) bool) []Misplacement {
	return misplacedAt(st, isVar, Places(st))
}

// misplacedAt checks the same DDL scope with either placement backend.
func misplacedAt(st Statement, isVar func(envsub.Placeholder) bool, places []Place) []Misplacement {
	var ranges [][2]int // token ranges checked
	if _, ok := ParseCreate(st); ok || st.Keyword(0) == kwReplace || st.Keyword(0) == kwAttach {
		ranges = [][2]int{{0, len(st.Tokens)}} // REPLACE TABLE and ATTACH: no place
	}
	for _, c := range Commands(st) {
		if definesCommand(st, c[0]) {
			ranges = append(ranges, c)
		}
	}
	placed := func(off int) bool {
		return slices.ContainsFunc(places, func(p Place) bool { return off >= p.Off && off < p.End })
	}
	out := make([]Misplacement, 0, len(ranges))
	for _, r := range ranges {
		out = append(out, misplacedIn(st.Tokens[r[0]:r[1]], placed, isVar)...)
	}

	return out
}

// misplacedIn returns the placeholders of toks that isVar accepts and that placed does not
// (by the offset of their $): bare or inside a literal or a quoted identifier.
func misplacedIn(toks []Token, placed func(int) bool, isVar func(envsub.Placeholder) bool) []Misplacement {
	var out []Misplacement
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if name, n := PlaceholderAt(toks, i); n > 0 {
			if isVar(envsub.Placeholder{Name: name, Line: t.Line, Valid: true}) && !placed(t.Off) {
				out = append(out, Misplacement{Name: name, Line: t.Line})
			}
			i += n - 1

			continue
		}
		if t.Kind != String && t.Kind != Ident {
			continue
		}
		for _, l := range envsub.ScanAt(t.Text) {
			if isVar(l.Placeholder) && !placed(t.Off+l.Off) {
				out = append(out, Misplacement{Name: l.Name, Line: t.Line + l.Line - 1})
			}
		}
	}

	return out
}

// valueRange returns the byte range of toks[from:to] when it is one value: a literal
// (string or number) or one placeholder.
func valueRange(toks []Token, from, to int) (int, int, bool) {
	switch {
	case to-from == 1 && (toks[from].Kind == String || toks[from].Kind == Number):
	case to-from == 4:
		if _, n := PlaceholderAt(toks, from); n != 4 {
			return 0, 0, false
		}
	default:
		return 0, 0, false
	}

	return toks[from].Off, toks[to-1].End, true
}

// arguments returns the token ranges [from, to) of the arguments of the parentheses that
// open at toks[open], split at the commas inside them and outside deeper parentheses.
func arguments(toks []Token, open int) [][2]int {
	closing := closingParen(toks, open)
	if closing <= open+1 {
		return nil
	}

	return split(toks, open+1, closing)
}

// split returns the ranges [from, to) of toks[from:to] between the commas outside
// parentheses.
func split(toks []Token, from, to int) [][2]int {
	var out [][2]int
	start, depth := from, 0
	for i := from; i < to; i++ {
		switch {
		case toks[i].Is("("):
			depth++
		case toks[i].Is(")"):
			depth--
		case depth == 0 && toks[i].Is(","):
			out = append(out, [2]int{start, i})
			start = i + 1
		}
	}

	return append(out, [2]int{start, to})
}

// closingParen returns the index of the parenthesis that closes toks[open], len(toks)
// when none does.
func closingParen(toks []Token, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		switch {
		case toks[i].Is("("):
			depth++
		case toks[i].Is(")"):
			depth--
			if depth == 0 {
				return i
			}
		}
	}

	return len(toks)
}
