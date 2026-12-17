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

// DefinitionPlaces returns the effective parameterizable addresses of a single
// definition. Unlike Places (which validates every occurrence), an overwritten
// setting contributes only its final value, or no place for a complex value.
func DefinitionPlaces(st Statement) map[string]Place {
	out := make(map[string]Place)
	for _, p := range Places(st) {
		out[p.Address] = p
	}
	if c, ok := ParseCreate(st); ok && c.Kind == Table {
		for _, e := range tableSettingEntries(st, c.End) {
			p, ok := settingPlace(st.Tokens, e)
			if ok {
				out[p.Address] = p
			} else {
				delete(out, p.Address)
			}
		}
	}
	return out
}

// tablePlaces selects the parameterizable values from shared storage clauses.
func tablePlaces(st Statement, after int) []Place {
	var out []Place
	for _, r := range storageClauses(st, after) {
		k, end := r[0], r[1]
		switch st.Keyword(k) {
		case "ENGINE":
			out = append(out, enginePlaces(st.Tokens, k+1, end)...)
		case kwTTL:
			if k+1 < end {
				out = append(out, Place{Address: "ttl", Off: st.Tokens[k+1].Off, End: st.Tokens[end-1].End})
			}
		case kwSettings:
			out = append(out, settingPlaces(st.Tokens, k+1, end)...)
		}
	}
	return out
}

// enginePlaces returns the places among the arguments of `[=] Name(args)` in
// toks[from:to] (EngineArgs).
func enginePlaces(toks []Token, from, to int) []Place {
	from, ok := engineHead(toks, from, to)
	if !ok || from+1 >= to || !toks[from+1].Is("(") {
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
// toks[from:to] whose value is one literal (including signed numbers) or one placeholder.
func settingPlaces(toks []Token, from, to int) []Place {
	var out []Place
	for _, e := range settingEntries(toks, from, to) {
		if p, ok := settingPlace(toks, e); ok {
			out = append(out, p)
		}
	}

	return out
}

func settingPlace(toks []Token, e [2]int) (Place, bool) {
	off, end, ok := valueRange(toks, e[0]+2, e[1])
	if !ok && (settingNumber(toks[e[0]+2:e[1]]) || e[1]-e[0] == 3 && toks[e[0]+2].Kind == Word) {
		off, end, ok = toks[e[0]+2].Off, toks[e[1]-1].End, true
	}
	return Place{Address: "setting." + toks[e[0]].Value, Off: off, End: end}, ok
}

// settingEntries finds assignments independently of the value's syntax.
// History needs to recognize writes even where a placeholder is not supported.
func settingEntries(toks []Token, from, to int) [][2]int {
	return slices.DeleteFunc(split(toks, from, to), func(e [2]int) bool {
		return e[1]-e[0] < 3 || !toks[e[0]].IsName() || !toks[e[0]+1].Is("=")
	})
}

// settingNumber recognizes numeric literal spellings split by our lexer:
// +300, -1, 1e+3, 1e-3, .5. The server validates their syntax and range.
func settingNumber(toks []Token) bool {
	if len(toks) > 0 && (toks[0].Is("+") || toks[0].Is("-")) {
		toks = toks[1:]
	}
	if len(toks) == 2 && toks[0].Is(".") && toks[1].Kind == Number {
		return true
	}
	if len(toks) == 1 {
		return toks[0].Kind == Number
	}
	return len(toks) == 3 && toks[0].Kind == Number &&
		strings.HasSuffix(strings.ToLower(toks[0].Text), "e") &&
		(toks[1].Is("+") || toks[1].Is("-")) && toks[2].Kind == Number
}

// sourceSpec reads the type and top-level scalar entries of a dictionary SOURCE.
// Nested calls (such as HTTP HEADERS) are not promoted to source keys.
func sourceSpec(st Statement, after int) (string, [][3]int) {
	toks := st.Tokens
	for k, t := range topLevel(toks) {
		if t.Off < after || !t.Is("SOURCE") || k+2 >= len(toks) ||
			!toks[k+1].Is("(") || !toks[k+2].IsName() {
			continue
		}
		typ := strings.ToUpper(toks[k+2].Value)
		if k+3 >= len(toks) || !toks[k+3].Is("(") {
			return typ, nil
		}
		return typ, sourceFields(toks, k+3)
	}
	return "", nil
}

// sourceFields returns the scalar key and value ranges within SOURCE's inner call.
func sourceFields(toks []Token, open int) [][3]int {
	var fields [][3]int
	closing := ClosingParen(toks, open)
	for i := open + 1; i < closing; {
		switch {
		case !toks[i].IsName() || i+1 >= closing:
			i++
		case toks[i+1].Is("("):
			i = ClosingParen(toks, i+1) + 1
		default:
			n := 1
			if _, p := PlaceholderAt(toks, i+1); p > 0 {
				n = p
			}
			if i+1+n > closing {
				return fields
			}
			fields = append(fields, [3]int{i, i + 1, i + 1 + n})
			i += 1 + n
		}
	}
	return fields
}

func sourcePlaces(st Statement, after int) []Place {
	_, fields := sourceSpec(st, after)
	var out []Place
	for _, f := range fields {
		name := strings.ToLower(st.Tokens[f[0]].Value)
		if off, end, ok := valueRange(st.Tokens, f[1], f[2]); ok && sourceKeys[name] {
			out = append(out, Place{Address: "source." + name, Off: off, End: end})
		}
	}
	return out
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
		case kwTTL:
			out = append(out, Place{Address: "ttl", Off: st.Tokens[from+2].Off, End: st.Tokens[to-1].End})
		}
	}

	return out
}

// Misplacement is a placeholder that stands in no place of its statement (Misplaced).
type Misplacement struct {
	Name string
	Line int
	Off  int // of its $ in the source
}

// Misplaced returns the placeholders that isVar accepts and that stand in no place of
// the statement (Places): in a CREATE TABLE | VIEW | MATERIALIZED VIEW | DICTIONARY
// (a CREATE … AS has no place after AS), in the commands of an ALTER TABLE that change
// the definition (not a mutation nor an operation on parts), and anywhere in a REPLACE
// TABLE or an ATTACH, whose object refresh takes from the server. Another statement
// (data, access) has none: what it writes is no part of the schema.
func Misplaced(st Statement, isVar func(envsub.Placeholder) bool) []Misplacement {
	var ranges [][2]int // token ranges checked
	if _, ok := ParseCreate(st); ok || st.Keyword(0) == kwReplace || st.Keyword(0) == kwAttach {
		ranges = [][2]int{{0, len(st.Tokens)}} // REPLACE TABLE and ATTACH: no place
	}
	for _, c := range Commands(st) {
		if definesCommand(st, c[0]) {
			ranges = append(ranges, c)
		}
	}
	places := Places(st)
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
				out = append(out, Misplacement{Name: name, Line: t.Line, Off: t.Off})
			}
			i += n - 1

			continue
		}
		if t.Kind != String && t.Kind != Ident {
			continue
		}
		for _, l := range envsub.ScanAt(t.Text) {
			if isVar(l.Placeholder) && !placed(t.Off+l.Off) {
				out = append(out, Misplacement{Name: l.Name, Line: t.Line + l.Line - 1, Off: t.Off + l.Off})
			}
		}
	}

	return out
}

// valueRange returns the byte range of toks[from:to] when it is one value: a literal
// (string or number) or one placeholder.
func valueRange(toks []Token, from, to int) (int, int, bool) {
	literal := to-from == 1 && (toks[from].Kind == String || toks[from].Kind == Number)
	if _, n := PlaceholderAt(toks, from); !literal && (n == 0 || n != to-from) {
		return 0, 0, false
	}

	return toks[from].Off, toks[to-1].End, true
}

// arguments returns the token ranges [from, to) of the arguments of the parentheses that
// open at toks[open], split at the commas inside them and outside deeper parentheses.
func arguments(toks []Token, open int) [][2]int {
	closing := ClosingParen(toks, open)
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
		case toks[i].Is("(") || toks[i].Is("[") || toks[i].Is("{"):
			depth++
		case toks[i].Is(")") || toks[i].Is("]") || toks[i].Is("}"):
			depth--
		case depth == 0 && toks[i].Is(","):
			out = append(out, [2]int{start, i})
			start = i + 1
		}
	}

	return append(out, [2]int{start, to})
}

// ClosingParen returns the index of the parenthesis that closes toks[open], len(toks)
// when none does.
func ClosingParen(toks []Token, open int) int {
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

// OpeningParen returns the index of the parenthesis toks[k] closes, -1 without one.
func OpeningParen(toks []Token, k int) int {
	depth := 0
	for ; k >= 0; k-- {
		switch {
		case toks[k].Is(")"):
			depth++
		case toks[k].Is("("):
			if depth--; depth == 0 {
				return k
			}
		}
	}

	return -1
}

// ListOf returns the FROM or JOIN whose list the comma toks[i] is in, the empty token in
// another list: before the comma are only names, aliases, calls and subqueries.
func ListOf(toks []Token, i int) Token {
	for j := i - 1; j >= 0; j-- {
		switch t := toks[j]; {
		case t.Is(")"):
			j = OpeningParen(toks, j)
		case t.Is("FROM"), t.Is("JOIN"):
			return t
		case t.Is("SELECT"), t.Is("ON"), t.Is("USING"), t.Is("PREWHERE"), t.Is("WHERE"),
			t.Is("BY"), t.Is("HAVING"), t.Is("LIMIT"), !t.IsName() && !t.Is(".") && !t.Is(","):
			return Token{}
		}
	}

	return Token{}
}
