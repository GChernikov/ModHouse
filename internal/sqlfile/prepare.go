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
//  1. ${NAME} placeholders are substituted via lookup, $${ becomes ${;
//  2. `-- +goose ENVSUB ON|OFF` lines are blanked;
//  3. `-- +goose Up` is prepended when the file has none;
//  4. a `;` is added after the last statement of each section when missing.
//
// A SET statement is an error (ErrSet). Errors are reported with line numbers of the
// raw file.
func Prepare(raw string, lookup envsub.Lookup) (string, error) {
	return PrepareQuoted(raw, lookup, lookup)
}

// PrepareQuoted is Prepare with placeholders inside single-quoted string literals
// substituted via quoted (schema refresh: sentinel values, docs/DESIGN.md "Schema
// refresh").
func PrepareQuoted(raw string, lookup, quoted envsub.Lookup) (string, error) {
	inString := InString(raw)
	src, err := envsub.ExpandAt(raw, func(name string, off int) (string, bool) {
		if inString(off) {
			return quoted(name)
		}

		return lookup(name)
	})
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

// InString returns whether an offset of src is inside a single-quoted string literal.
func InString(src string) func(off int) bool {
	var spans []Token
	for _, t := range Lex(src) {
		if t.Kind == String && strings.HasPrefix(t.Text, "'") {
			spans = append(spans, t)
		}
	}

	return func(off int) bool {
		i := sort.Search(len(spans), func(i int) bool { return spans[i].End > off })

		return i < len(spans) && spans[i].Off < off
	}
}
