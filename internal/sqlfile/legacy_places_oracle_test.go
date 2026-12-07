package sqlfile

// Historical lexical implementation retained solely as a test oracle. It is
// excluded from the binary and never used as a fallback.
import (
 "slices"
 "strconv"
 "strings"
 "github.com/gchernikov/modhouse/internal/envsub"
)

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


// Misplaced returns the placeholders that isVar accepts and that stand in no place of
// the statement (Places): in a CREATE TABLE | VIEW | MATERIALIZED VIEW | DICTIONARY
// (a CREATE … AS has no place after AS), in the commands of an ALTER TABLE that change
// the definition (not a mutation nor an operation on parts), and anywhere in a REPLACE
// TABLE or an ATTACH, whose object refresh takes from the server. Another statement
// (data, access) has none: what it writes is no part of the schema.
func Misplaced(st Statement, isVar func(envsub.Placeholder) bool) []Misplacement {
	return misplacedAt(st, isVar, Places(st))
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


// SourceType returns the type of the SOURCE of a CREATE DICTIONARY, upper-cased: "" for
// another statement.
func SourceType(st Statement) string {
	c, ok := ParseCreate(st)
	if !ok || c.Kind != Dictionary {
		return ""
	}
	for k, t := range topLevel(st.Tokens) {
		if t.Off >= c.End && t.Is("SOURCE") && k+2 < len(st.Tokens) && st.Tokens[k+1].Is("(") &&
			st.Tokens[k+2].IsName() {
			return strings.ToUpper(st.Tokens[k+2].Value)
		}
	}

	return ""
}

// NamedCollection returns the named collection a CREATE names for its connection: the
// first argument of its engine written as a name (Kafka(my_collection), S3(nc, …)), or
// the NAME of the SOURCE of a dictionary; "" when it names none.
func NamedCollection(st Statement) string {
	c, ok := ParseCreate(st)
	if !ok {
		return ""
	}
	for k, t := range topLevel(st.Tokens) {
		switch {
		case t.Off < c.End:
		case c.Kind == Table && t.Is("ENGINE"):
			return engineCollection(st.Tokens, k+1)
		case c.Kind == Dictionary && t.Is("SOURCE"):
			return sourceCollection(st.Tokens, k+3)
		}
	}

	return ""
}

// engineCollection returns the first argument of `[=] Engine(name, …)` from toks[i]
// when the engine takes a named collection and the argument is a name.
func engineCollection(toks []Token, i int) string {
	if i < len(toks) && toks[i].Is("=") {
		i++
	}
	if i+3 < len(toks) && toks[i].IsName() && collectionEngines[toks[i].Value] && toks[i+1].Is("(") &&
		toks[i+2].Kind == Word && (toks[i+3].Is(",") || toks[i+3].Is(")")) {
		return toks[i+2].Value
	}

	return ""
}

// sourceCollection returns the NAME of the type of a SOURCE whose parentheses open at
// toks[open].
func sourceCollection(toks []Token, open int) string {
	if open >= len(toks) || !toks[open].Is("(") {
		return ""
	}
	for i := open + 1; i+1 < closingParen(toks, open); i++ {
		if toks[i].Is("NAME") && (toks[i+1].IsName() || toks[i+1].IsQuoted()) {
			return Unquote(toks[i+1].Text)
		}
	}

	return ""
}


// URLPlaces returns the places of a statement whose value is a URL: the URL argument of an
// engine of engineRoles, the url of a dictionary SOURCE. Its credentials and query may
// hold a secret, which releases before 26.3 show.
func URLPlaces(st Statement) []Place {
	engine := EngineOf(st)
	var out []Place
	for _, p := range Places(st) {
		if PlaceRole(engine, p.Address).Kind == RoleURL {
			out = append(out, p)
		}
	}

	return out
}
