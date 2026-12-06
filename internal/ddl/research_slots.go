//go:build research

package ddl

// Research prototype of 2026-12-06 (docs/research/PARAMETRISATION.md), not built by
// default: the places of an object a statement writes whole (slots), found by the
// structure of the DDL as the server formats it, never by values. Schema refresh would
// put the placeholders of the history into the server's DDL slot by slot: the last
// statement that wrote a slot gives its text. It replaces the alignment of Template
// (a longest common subsequence of tokens, a marker matched by its value).

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Span is the text of a slot in a DDL: [Off, End).
type Span struct{ Off, End int }

// columnClauses start a clause of a column definition.
var columnClauses = map[string]string{
	"DEFAULT": "default", "MATERIALIZED": "default", "ALIAS": "default", "EPHEMERAL": "default",
	"COMMENT": "comment", "CODEC": "codec", "TTL": "ttl", "STATISTICS": "", "SETTINGS": "", "PRIMARY": "",
}

// objectClauses start a clause of a CREATE after its columns.
var objectClauses = map[string]string{
	"ENGINE": "engine", "PARTITION": "", "PRIMARY": "", "ORDER": "", "SAMPLE": "", "TTL": "ttl",
	"SETTINGS": "settings", "COMMENT": "comment", "AS": "query", "DEFINER": "", "SQL": "", "SOURCE": "source",
	"LIFETIME": "lifetime", "LAYOUT": "layout", "RANGE": "", "EMPTY": "", "POPULATE": "", "TO": "",
	"REFRESH": "refresh", "APPEND": "", "DEPENDS": "",
}

// SlotsOf returns the slots of a CREATE as formatQuerySingleLine prints it, by path:
// setting.<name>, column.<name>.<default|comment|codec|ttl>, comment, ttl, engine,
// query, source, lifetime, layout, refresh.
func SlotsOf(ddl string) map[string]Span {
	toks := sqlfile.LexCode(ddl)
	out := map[string]Span{}
	i := columnList(toks)
	if i >= 0 {
		end := closing(toks, i)
		for _, el := range split(toks, i+1, end) {
			column(toks, el, out)
		}
		i = end + 1
	} else {
		i = 0
	}
	// The clauses after the columns, each up to the next one; the query of a view runs to
	// a COMMENT after it or to the end.
	var starts []int
	for j, depth := i, 0; j < len(toks); j++ {
		switch {
		case toks[j].Is("("):
			depth++
		case toks[j].Is(")"):
			depth--
		case depth == 0 && toks[j].Kind == sqlfile.Word:
			if _, ok := objectClauses[strings.ToUpper(toks[j].Text)]; ok && !inQuery(toks, starts) {
				starts = append(starts, j)
			} else if toks[j].Is("COMMENT") {
				starts = append(starts, j) // the comment after the query of a view
			}
		}
	}
	for n, s := range starts {
		end := len(toks) - 1
		if n+1 < len(starts) {
			end = starts[n+1] - 1
		}
		kw := strings.ToUpper(toks[s].Text)
		name := objectClauses[kw]
		v := s + 1
		switch kw {
		case "ENGINE", "DEFINER":
			v = s + 2 // ENGINE = …
		case "SETTINGS":
			settings(toks, v, end, out)

			continue
		}
		if name != "" && v <= end {
			out[name] = Span{toks[v].Off, toks[end].End}
		}
	}

	return out
}

// ColumnNames returns the columns of a CREATE as formatQuerySingleLine prints it.
func ColumnNames(ddl string) []string {
	toks := sqlfile.LexCode(ddl)
	i := columnList(toks)
	if i < 0 {
		return nil
	}
	var out []string
	for _, el := range split(toks, i+1, closing(toks, i)) {
		if f := toks[el[0]]; f.IsName() && !f.Is("INDEX") && !f.Is("PROJECTION") && !f.Is("CONSTRAINT") {
			out = append(out, f.Value)
		}
	}

	return out
}

// inQuery reports whether the last clause started is the query of a view.
func inQuery(toks []sqlfile.Token, starts []int) bool {
	return len(starts) > 0 && toks[starts[len(starts)-1]].Is("AS")
}

// columnList returns the index of the parenthesis that opens the columns: the first one
// at depth 0 after a space (a call is written without one), -1 when there is none.
func columnList(toks []sqlfile.Token) int {
	for j := 1; j < len(toks); j++ {
		if toks[j].Is("(") && toks[j].Off > toks[j-1].End {
			return j
		}
		if toks[j].Kind == sqlfile.Word && objectClauses[strings.ToUpper(toks[j].Text)] != "" && !toks[j].Is("TO") &&
			!toks[j].Is("REFRESH") {
			return -1
		}
	}

	return -1
}

func closing(toks []sqlfile.Token, open int) int {
	depth := 0
	for j := open; j < len(toks); j++ {
		if toks[j].Is("(") {
			depth++
		} else if toks[j].Is(")") {
			if depth--; depth == 0 {
				return j
			}
		}
	}

	return len(toks) - 1
}

// split returns the elements [from, to) of a list separated by commas at its depth.
func split(toks []sqlfile.Token, from, to int) [][2]int {
	var out [][2]int
	start, depth := from, 0
	for j := from; j < to; j++ {
		switch {
		case toks[j].Is("("):
			depth++
		case toks[j].Is(")"):
			depth--
		case toks[j].Is(",") && depth == 0:
			out = append(out, [2]int{start, j})
			start = j + 1
		}
	}
	if start < to {
		out = append(out, [2]int{start, to})
	}

	return out
}

// column adds the slots of a column definition toks[el[0]:el[1]].
func column(toks []sqlfile.Token, el [2]int, out map[string]Span) {
	first := toks[el[0]]
	if !first.IsName() || first.Is("INDEX") || first.Is("PROJECTION") || first.Is("CONSTRAINT") {
		return
	}
	name := first.Value
	var starts []int
	for j, depth := el[0]+1, 0; j < el[1]; j++ {
		switch {
		case toks[j].Is("("):
			depth++
		case toks[j].Is(")"):
			depth--
		case depth == 0 && toks[j].Kind == sqlfile.Word:
			if _, ok := columnClauses[strings.ToUpper(toks[j].Text)]; ok {
				starts = append(starts, j)
			}
		}
	}
	for n, s := range starts {
		end := el[1] - 1
		if n+1 < len(starts) {
			end = starts[n+1] - 1
		}
		clause := columnClauses[strings.ToUpper(toks[s].Text)]
		v := s + 1
		if clause == "codec" {
			v = s // CODEC(…) whole
		}
		if clause != "" && v <= end {
			out["column."+name+"."+clause] = Span{toks[v].Off, toks[end].End}
		}
	}
}

// settings adds setting.<name> for each name = value of toks[from:to+1].
func settings(toks []sqlfile.Token, from, to int, out map[string]Span) {
	if from <= to && toks[from].Is("(") { // SETTINGS(…) of a dictionary
		from, to = from+1, closing(toks, from)-1
	}
	for _, el := range split(toks, from, to+1) {
		if el[1]-el[0] >= 3 && toks[el[0]+1].Is("=") {
			out["setting."+toks[el[0]].Text] = Span{toks[el[0]+2].Off, toks[el[1]-1].End}
		}
	}
}

// Write is what a statement does to a slot: Text is the slot as the statement writes it
// (formatted, markers in place); Absent removes it.
type Write struct {
	Text   string
	Absent bool
}

// WritesOfAlter returns the slots an ALTER TABLE as formatQuerySingleLine prints it
// writes (every command in parentheses), and the columns it adds, drops and renames;
// columns are the columns the object has before it, updated in place. A command that
// is no write of a slot (ADD INDEX, a mutation) writes nothing; ok is false for one the
// prototype does not know and that names a column of the object, or a slot it cannot
// tell.
func WritesOfAlter(ddl string, columns map[string]bool) (map[string]Write, map[string]string, bool) {
	toks := sqlfile.LexCode(ddl)
	writes := map[string]Write{}
	renamed := map[string]string{} // old column → new
	ok := true
	for _, c := range commands(toks) {
		cmd := toks[c[0]:c[1]]
		w := func(n int) string { // the n-th word, upper case
			if n < len(cmd) {
				return strings.ToUpper(cmd[n].Text)
			}

			return ""
		}
		text := func(from int) string { return ddl[cmd[from].Off:cmd[len(cmd)-1].End] }
		switch {
		case w(0) == "MODIFY" && w(1) == "SETTING":
			m := map[string]Span{}
			settings(cmd, 2, len(cmd)-1, m)
			for p, s := range m {
				writes[p] = Write{Text: ddl[s.Off:s.End]}
			}
		case w(0) == "RESET" && w(1) == "SETTING":
			for _, t := range cmd[2:] {
				if t.Kind == sqlfile.Word {
					writes["setting."+t.Text] = Write{Absent: true}
				}
			}
		case w(0) == "MODIFY" && (w(1) == "COMMENT" || w(1) == "TTL" || w(1) == "QUERY" || w(1) == "REFRESH"):
			writes[strings.ToLower(w(1))] = Write{Text: text(2)}
		case w(0) == "REMOVE" && w(1) == "TTL":
			writes["ttl"] = Write{Absent: true}
		case w(0) == "COMMENT" && w(1) == "COLUMN":
			n := 2
			if w(2) == "IF" {
				n = 4
			}
			if columns[cmd[n].Value] {
				writes["column."+cmd[n].Value+".comment"] = Write{Text: text(n + 1)}
			}
		case (w(0) == "MODIFY" || w(0) == "ADD") && w(1) == "COLUMN":
			n, cond := 2, false
			if w(2) == "IF" {
				n, cond = 4, true
				if w(3) == "NOT" {
					n = 5
				}
			}
			name := cmd[n].Value
			exists := columns[name]
			if cond && ((w(0) == "ADD" && exists) || (w(0) == "MODIFY" && !exists)) {
				continue // IF NOT EXISTS of an existing column, IF EXISTS of a missing one
			}
			def := map[string]Span{}
			column(cmd, [2]int{n, len(cmd)}, def)
			if w(0) == "ADD" {
				columns[name] = true
				for _, cl := range []string{"default", "comment", "codec", "ttl"} {
					writes["column."+name+"."+cl] = Write{Absent: true}
				}
			}
			for p, s := range def {
				writes[p] = Write{Text: ddl[s.Off:s.End]}
			}
			for j := n + 1; j+1 < len(cmd); j++ {
				if cmd[j].Is("REMOVE") {
					if cl := columnClauses[strings.ToUpper(cmd[j+1].Text)]; cl != "" {
						writes["column."+name+"."+cl] = Write{Absent: true}
					}
				}
			}
		case w(0) == "DROP" && w(1) == "COLUMN":
			n := 2
			if w(2) == "IF" {
				n = 4
			}
			name := cmd[n].Value
			if columns[name] {
				delete(columns, name)
				for _, cl := range []string{"default", "comment", "codec", "ttl"} {
					writes["column."+name+"."+cl] = Write{Absent: true}
				}
			}
		case w(0) == "RENAME" && w(1) == "COLUMN":
			n := 2
			if w(2) == "IF" {
				n = 4
			}
			from, to := cmd[n].Value, cmd[n+2].Value
			if columns[from] {
				delete(columns, from)
				columns[to] = true
				renamed[from] = to
			}
		case w(0) == "ADD" || w(0) == "DROP" || w(0) == "MATERIALIZE" || w(0) == "CLEAR" || w(0) == "DELETE" ||
			w(0) == "UPDATE" || w(0) == "FREEZE":
			// an index, a projection, a constraint, a statistic, a mutation: no slot
		default:
			for _, t := range cmd {
				if t.IsName() && columns[t.Value] {
					ok = false
				}
			}
		}
	}

	return writes, renamed, ok
}

// commands returns the commands of a formatted ALTER TABLE: the groups in parentheses
// after its header.
func commands(toks []sqlfile.Token) [][2]int {
	var out [][2]int
	for j, depth := 0, 0; j < len(toks); j++ {
		switch {
		case toks[j].Is("("):
			if depth == 0 && toks[j].Off > toks[j-1].End || depth == 0 && toks[j-1].Is(",") {
				end := closing(toks, j)
				out = append(out, [2]int{j + 1, end})
				j = end

				continue
			}
			depth++
		case toks[j].Is(")"):
			depth--
		}
	}

	return out
}

// Marked is a statement with a marker in place of each placeholder that isVar accepts:
// a string literal with one becomes 'modhouse_slot_<n>', a placeholder that is a token
// of its own becomes the number markerBase+n; the others are expanded. Texts are what
// the statement writes in place of each marker.
type SlotMarked struct {
	SQL   string
	Texts map[string]string // by marker as the formatter prints it
}

// MarkSlots marks def (not formatted) for the slots.
func MarkSlots(def string, lookup envsub.Lookup, isVar func(envsub.Placeholder) bool) (SlotMarked, error) {
	m := SlotMarked{Texts: map[string]string{}}
	toks := sqlfile.LexCode(def)
	var edits []edit
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.IsQuoted() {
			if slices.ContainsFunc(envsub.Scan(t.Text), isVar) {
				mk := fmt.Sprintf("'modhouse_slot_%d'", len(m.Texts))
				m.Texts[mk] = t.Text
				edits = append(edits, edit{t.Off, t.End, mk})
			}

			continue
		}
		if name, n := sqlfile.PlaceholderAt(toks, i); n > 0 {
			if isVar(envsub.Placeholder{Name: name, Valid: true}) {
				mk := strconv.Itoa(markerBase + len(m.Texts))
				m.Texts[mk] = "${" + name + "}"
				edits = append(edits, edit{t.Off, toks[i+n-1].End, mk})
			}
			i += n - 1
		}
	}
	sql, err := sqlfile.Expand(apply(def, edits), lookup)
	if err != nil {
		return SlotMarked{}, err //nolint:wrapcheck // research
	}
	m.SQL = sql

	return m, nil
}

// Unmark writes back the texts of the markers in a formatted slot.
func (m SlotMarked) Unmark(s string) string {
	toks := sqlfile.LexCode(s)
	var edits []edit
	for _, t := range toks {
		if txt, ok := m.Texts[t.Text]; ok {
			edits = append(edits, edit{t.Off, t.End, txt})
		}
	}

	return apply(s, edits)
}

// HasMarker reports whether a formatted slot holds a marker of m.
func (m SlotMarked) HasMarker(s string) bool {
	for _, t := range sqlfile.LexCode(s) {
		if _, ok := m.Texts[t.Text]; ok {
			return true
		}
	}

	return false
}

// Transplant writes into target (a CREATE as formatQuerySingleLine prints it) the text
// of each slot of writes, in place of what the server shows there. A slot written with
// a placeholder that the target does not have is an error: the history and the server
// disagree.
func Transplant(target string, writes map[string]string) (string, error) {
	slots := SlotsOf(target)
	var edits []edit
	for _, p := range slices.Sorted(maps.Keys(writes)) {
		s, ok := slots[p]
		if !ok {
			return "", fmt.Errorf("slot %s: written with a placeholder, not in the DDL of the server", p)
		}
		edits = append(edits, edit{s.Off, s.End, writes[p]})
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.off - b.off })

	return apply(target, edits), nil
}
