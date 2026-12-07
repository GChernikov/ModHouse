package ddl

import (
 "strconv"
 "strings"
 "github.com/gchernikov/modhouse/internal/envsub"
 "github.com/gchernikov/modhouse/internal/sqlfile"
)

// Legacy marker implementation retained only as a comparison oracle.
// markPlaceholders returns text with a marker in place of each string literal with a
// placeholder and of each bare placeholder, and the text each marker stands for. A
// marker occurs nowhere in text.
func markPlaceholders(text string) (string, map[string]string) {
	prefix := "modhouse_placeholder_"
	for strings.Contains(text, prefix) {
		prefix += "x_"
	}
	base := 9137000000000000
	for strings.Contains(text, strconv.Itoa(base/1000)) {
		base += 1000000000000
	}
	markers := make(map[string]string)
	var edits []edit
	toks := sqlfile.LexCode(text)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		var marker string
		end := t.End
		if _, n := sqlfile.PlaceholderAt(toks, i); n > 0 {
			marker = strconv.Itoa(base + len(markers))
			end = toks[i+n-1].End
			i += n - 1
		} else if t.IsQuoted() && len(envsub.Scan(t.Text)) > 0 {
			marker = sqlfile.QuoteString(prefix + strconv.Itoa(len(markers)))
		} else {
			continue
		}
		markers[marker] = text[t.Off:end]
		edits = append(edits, edit{t.Off, end, marker})
	}

	return apply(text, edits), markers
}
