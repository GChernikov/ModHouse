package sqlfile

import (
	"iter"
	"strings"
)

// Section is the section (Up or Down) a statement belongs to.
type Section int

const (
	Up Section = iota + 1
	Down
)

// Annotation is a recognized section or block marker: `-- +modhouse <word>` or
// `-- +goose <word>`.
type Annotation string

const (
	AnnotationUp             Annotation = "up"
	AnnotationDown           Annotation = "down"
	AnnotationStatementBegin Annotation = "statementbegin"
	AnnotationStatementEnd   Annotation = "statementend"
	AnnotationEnvsub         Annotation = "envsub"
	// AnnotationNoTransaction is goose's `NO TRANSACTION`: ClickHouse has none.
	AnnotationNoTransaction Annotation = "no"
)

// Statement is one SQL statement without comments and without the terminating `;`.
type Statement struct {
	Tokens  []Token
	Line    int // line of the first token
	Section Section
	// Allow are the exceptions written before the statement (`-- +modhouse allow`).
	Allow []Allow
}

// EndLine returns the line of the last token of the statement.
func (s Statement) EndLine() int {
	if len(s.Tokens) == 0 {
		return s.Line
	}
	t := s.Tokens[len(s.Tokens)-1]

	return t.Line + strings.Count(t.Text, "\n")
}

// Keyword returns the upper-cased i-th token if it is a word, otherwise "".
func (s Statement) Keyword(i int) string {
	if i < 0 || i >= len(s.Tokens) || s.Tokens[i].Kind != Word {
		return ""
	}

	return strings.ToUpper(s.Tokens[i].Text)
}

// Text returns the statement source reconstructed with single spaces between tokens.
func (s Statement) Text() string {
	parts := make([]string, len(s.Tokens))
	for i, t := range s.Tokens {
		parts[i] = t.Text
	}

	return strings.Join(parts, " ")
}

// Statements splits src into statements. Statements before any section marker and after
// `-- +modhouse up` (`-- +goose Up`) are in section Up; after `-- +modhouse down` in
// section Down. A `;` separates statements; inside `statement begin` / `statement end`
// only the end does. Malformed markers are found by MarkerErrors.
func Statements(src string) []Statement {
	var (
		out     []Statement
		cur     []Token
		section = Up
		inBlock bool
		allow   []Allow // of the next statement
	)
	flush := func() {
		for len(cur) > 0 && cur[len(cur)-1].Is(";") {
			cur = cur[:len(cur)-1]
		}
		if len(cur) > 0 {
			out = append(out, Statement{Tokens: cur, Line: cur[0].Line, Section: section, Allow: allow})
			allow = nil
		}
		cur = nil
	}

	for _, t := range Lex(src) {
		if a, ok := ParseAllow(t); ok && len(cur) == 0 {
			allow = append(allow, a)

			continue
		}
		if t.Kind == Comment {
			switch ParseAnnotation(t.Text) {
			case AnnotationUp:
				flush()
				section = Up
			case AnnotationDown:
				flush()
				section = Down
			case AnnotationStatementBegin:
				flush()
				inBlock = true
			case AnnotationStatementEnd:
				flush()
				inBlock = false
			case AnnotationEnvsub, AnnotationNoTransaction, "":
			}

			continue
		}
		if t.Is(";") && !inBlock {
			flush()

			continue
		}
		cur = append(cur, t)
	}
	flush()

	return out
}

// topLevel yields the indexes and tokens of toks outside parentheses; the parentheses
// themselves are not yielded.
func topLevel(toks []Token) iter.Seq2[int, Token] {
	return func(yield func(int, Token) bool) {
		depth := 0
		for i, t := range toks {
			switch {
			case t.Is("("):
				depth++
			case t.Is(")"):
				depth--
			case depth > 0:
			case !yield(i, t):
				return
			}
		}
	}
}

// UpTexts returns the statements of the Up section as they stand in src, each from its
// first to its last token: comments inside a statement are kept, those between
// statements and the ; left out.
func UpTexts(src string) []string {
	var out []string
	for _, s := range Statements(src) {
		if s.Section == Up {
			out = append(out, src[s.Tokens[0].Off:s.Tokens[len(s.Tokens)-1].End])
		}
	}

	return out
}
