package sqlfile

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
)

// Checksum is the SHA-256 of the raw file bytes, before any processing.
func Checksum(raw []byte) string {
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// Prepare turns a raw SQL file into the text given to goose
// (docs/spec/MODULE_FORMAT.md, "SQL file processing"):
//
//  1. ${NAME} placeholders are substituted via lookup, $${ becomes ${; inside a
//     string literal the value is escaped (Expand);
//  2. `-- +goose ENVSUB ON|OFF` lines are blanked;
//  3. `-- +goose Up` is prepended when the file has none;
//  4. a `;` is added after the last statement of each section when missing.
//
// A SET statement is an error (ErrSet). Errors are reported with line numbers of the
// raw file.
func Prepare(raw string, lookup envsub.Lookup) (string, error) {
	src, err := Expand(raw, lookup)
	if err != nil {
		return "", err
	}
	for _, s := range Statements(src) {
		if IsSet(s) {
			return "", fmt.Errorf("line %d: %w", s.Line, ErrSet)
		}
	}

	lines := strings.SplitAfter(src, "\n")
	hasUp := false
	for i, line := range lines {
		switch ParseAnnotation(strings.TrimSpace(line)) {
		case AnnotationEnvsub:
			// Keep the line break so that line numbers stay as in the file.
			lines[i] = line[len(strings.TrimRight(line, "\r\n")):]
		case AnnotationUp:
			hasUp = true
		case AnnotationDown, AnnotationStatementBegin, AnnotationStatementEnd, "":
		}
	}
	src = strings.Join(lines, "")
	if !hasUp {
		src = "-- +goose Up\n" + src
	}

	return terminate(src), nil
}

// terminate inserts `;` after the last non-comment token before every
// `-- +goose Down` annotation and at the end of the input, unless it already is `;`.
func terminate(src string) string {
	var inserts []int
	last := -1 // index of the last non-comment token of the current section
	toks := Lex(src)
	closeSection := func() {
		if last >= 0 && !toks[last].Is(";") {
			inserts = append(inserts, toks[last].End)
		}
		last = -1
	}
	for i, t := range toks {
		switch {
		case t.Kind != Comment:
			last = i
		case ParseAnnotation(t.Text) == AnnotationDown:
			closeSection()
		case ParseAnnotation(t.Text) == AnnotationStatementEnd:
			// A block is terminated by its annotation.
			last = -1
		}
	}
	closeSection()

	var b strings.Builder
	prev := 0
	for _, off := range inserts {
		b.WriteString(src[prev:off])
		b.WriteByte(';')
		prev = off
	}
	b.WriteString(src[prev:])

	return b.String()
}

// HasDown reports whether the file has a `-- +goose Down` section with at least one
// statement.
func HasDown(raw string) bool {
	for _, s := range Statements(raw) {
		if s.Section == Down {
			return true
		}
	}

	return false
}

// Expand substitutes the ${NAME} placeholders of SQL via lookup ($${ becomes ${). Inside
// a single-quoted string literal a value means its characters: ' and \ are escaped,
// once per level of literals around it (a literal inside the QUERY of a dictionary is
// escaped twice), so that any value, a password with a quote, keeps the SQL valid.
func Expand(src string, lookup envsub.Lookup) (string, error) {
	depth := literalDepth(src)

	//nolint:wrapcheck // names the variable and line
	return envsub.ExpandAt(src, func(name string, off int) (string, bool) {
		v, ok := lookup(name)
		for range depth(off) {
			v = literalEscaper.Replace(v)
		}

		return v, ok
	})
}

var literalEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// literalDepth returns the number of single-quoted string literals around an offset of
// src: 0 outside, 1 inside a literal, 2 inside a literal written in a literal (\'…\'
// or ”…” in the QUERY of a dictionary), and so on. src is lexed once.
func literalDepth(src string) func(off int) int {
	var literals []Token
	for _, t := range Lex(src) {
		if t.IsQuoted() {
			literals = append(literals, t)
		}
	}

	return func(off int) int {
		// Literals do not overlap: the one around off is the first that ends after it.
		i := sort.Search(len(literals), func(i int) bool { return literals[i].End-1 > off })
		if i == len(literals) || off <= literals[i].Off {
			return 0
		}
		t := literals[i]
		body, at := literalValue(src[t.Off+1 : t.End-1])
		if j := sort.SearchInts(at, off-t.Off-1); j < len(at) && at[j] == off-t.Off-1 {
			return 1 + literalDepth(body)(j)
		}

		return 1
	}
}

// literalValue returns the value of the body of a single-quoted literal and, for each
// byte of it, its offset in the body.
func literalValue(body string) (string, []int) {
	var (
		b  strings.Builder
		at []int
	)
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '\\' && i+1 < len(body):
			var n int
			c, n = unescape(body[i+1:])
			i += n
		case c == '\'' && i+1 < len(body) && body[i+1] == '\'':
			i++
		}
		b.WriteByte(c)
		at = append(at, i)
	}

	return b.String(), at
}
