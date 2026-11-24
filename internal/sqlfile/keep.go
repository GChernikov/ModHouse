package sqlfile

import "strings"

// Setting is one entry `name = value` of a SETTINGS clause, as written.
type Setting struct {
	Name string
	Text string
}

// TableSettings returns the entries of the SETTINGS clause of a CREATE TABLE: the
// clause of the table, at depth 0 before any AS (the SETTINGS of a query after AS are
// the query's). nil for another statement.
func TableSettings(st Statement) []Setting {
	c, ok := ParseCreate(st)
	if !ok || c.Kind != Table {
		return nil
	}
	start := -1
	for i, t := range topLevel(st.Tokens) {
		if t.Off < c.End {
			continue
		}
		if t.Is("AS") {
			break
		}
		if t.Is("SETTINGS") {
			start = i + 1
		}
	}
	if start < 0 {
		return nil
	}
	var out []Setting
	first := start
	flush := func(last int) {
		if last < first || st.Tokens[first].Kind != Word && st.Tokens[first].Kind != Ident {
			return
		}
		texts := make([]string, 0, last-first+1)
		for _, t := range st.Tokens[first : last+1] {
			texts = append(texts, t.Text)
		}
		out = append(out, Setting{Name: st.Tokens[first].Value, Text: strings.Join(texts, " ")})
	}
	depth := 0
	for i := start; i < len(st.Tokens); i++ {
		t := st.Tokens[i]
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		case depth > 0:
		case t.Is(","):
			flush(i - 1)
			first = i + 1
		case t.Is("COMMENT"):
			flush(i - 1)

			return out
		}
	}
	flush(len(st.Tokens) - 1)

	return out
}

// WithSettings returns the CREATE TABLE src (one statement) with the settings added at
// the start of its SETTINGS clause, or in a new clause before its COMMENT or at its end;
// src unchanged without settings or a CREATE TABLE.
func WithSettings(src string, add []Setting) string {
	sts := Statements(src)
	if len(add) == 0 || len(sts) == 0 {
		return src
	}
	st := sts[0]
	c, ok := ParseCreate(st)
	if !ok || c.Kind != Table {
		return src
	}
	texts := make([]string, len(add))
	for i, s := range add {
		texts[i] = s.Text
	}
	list := strings.Join(texts, ", ")
	at, insert := st.Tokens[len(st.Tokens)-1].End, " SETTINGS "+list
	for _, t := range topLevel(st.Tokens) {
		if t.Off < c.End {
			continue
		}
		if t.Is("AS") {
			break
		}
		if t.Is("SETTINGS") {
			return src[:t.End] + " " + list + "," + src[t.End:]
		}
		if t.Is("COMMENT") {
			at, insert = t.Off, "SETTINGS "+list+" "
		}
	}

	return src[:at] + insert + src[at:]
}

// WithEmpty returns the CREATE MATERIALIZED VIEW src (one statement) with EMPTY before
// its DEFINER, SQL SECURITY or AS at depth 0, where the server takes it (it does not
// keep EMPTY in the DDL it shows); src unchanged when it has EMPTY or is another
// statement.
func WithEmpty(src string) string {
	sts := Statements(src)
	if len(sts) == 0 {
		return src
	}
	st := sts[0]
	c, ok := ParseCreate(st)
	if !ok || c.Kind != MaterializedView {
		return src
	}
	for _, t := range topLevel(st.Tokens) {
		switch {
		case t.Off < c.End:
		case t.Is("EMPTY"):
			return src
		case t.Is("DEFINER"), t.Is("SQL"), t.Is("AS"):
			return src[:t.Off] + "EMPTY " + src[t.Off:]
		}
	}

	return src
}
