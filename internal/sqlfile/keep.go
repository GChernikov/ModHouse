package sqlfile

import "strings"

const (
	kwTTL      = "TTL"
	kwSettings = "SETTINGS"
)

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
	var out []Setting
	index := make(map[string]int)
	for _, e := range tableSettingEntries(st, c.End) {
		texts := make([]string, 0, e[1]-e[0])
		for _, t := range st.Tokens[e[0]:e[1]] {
			texts = append(texts, t.Text)
		}
		s := Setting{Name: st.Tokens[e[0]].Value, Text: strings.Join(texts, " ")}
		if i, ok := index[s.Name]; ok {
			out[i] = s
		} else {
			index[s.Name] = len(out)
			out = append(out, s)
		}
	}
	return out
}

// tableSettingEntries returns all assignments in source order, including
// assignments whose values cannot be parameterized.
func tableSettingEntries(st Statement, after int) [][2]int {
	var out [][2]int
	for _, r := range storageClauses(st, after) {
		if st.Keyword(r[0]) == kwSettings {
			out = append(out, settingEntries(st.Tokens, r[0]+1, r[1])...)
		}
	}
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
		if t.Is(kwSettings) {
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

// storageClauses returns token ranges of top-level storage clauses, ending
// at AS (the remaining tokens belong to a query or copy source).
func storageClauses(st Statement, after int) [][2]int {
	var out [][2]int
	for i, t := range topLevel(st.Tokens) {
		if t.Off < after || t.Kind != Word {
			continue
		}
		switch strings.ToUpper(t.Text) {
		case "ENGINE", "PARTITION", "PRIMARY", "ORDER", "SAMPLE", kwTTL, kwSettings, "COMMENT", "AS", "EMPTY":
			if len(out) > 0 {
				out[len(out)-1][1] = i
			}
			if t.Is("AS") {
				return out
			}
			out = append(out, [2]int{i, len(st.Tokens)})
		}
	}
	return out
}

// engineHead recognizes [=] Engine within the given clause.
func engineHead(toks []Token, from, to int) (int, bool) {
	if from < to && toks[from].Is("=") {
		from++
	}
	return from, from < to && toks[from].IsName()
}

// tableEngineHead also recognizes an engine after AS other. That is useful
// for classifying the object, but does not make the arguments parameterizable.
func tableEngineHead(st Statement, after int) (int, bool) {
	for i, t := range topLevel(st.Tokens) {
		if t.Off >= after && t.Is("ENGINE") {
			return engineHead(st.Tokens, i+1, len(st.Tokens))
		}
	}
	return 0, false
}
