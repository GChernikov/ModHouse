// Package sqlfile prepares SQL files for execution and analyses their statements.
//
// The analysis is lexical: comments, string literals and quoted identifiers are
// recognized, so keywords inside them are never matched. It is not a full ClickHouse
// parser; it extracts what the static rules need (created / dropped / altered objects,
// ON CLUSTER, IF [NOT] EXISTS).
package sqlfile

import "strings"

// Kind is a token kind.
type Kind int

const (
	Word    Kind = iota + 1 // unquoted identifier or keyword
	Ident                   // `quoted` or "quoted" identifier; Value is unquoted
	String                  // 'string' or $tag$heredoc$tag$
	Number                  // numeric literal
	Punct                   // any other single character
	Comment                 // -- ..., # ..., /* ... */
)

// Token is a lexical token. Off and End are byte offsets in the source.
type Token struct {
	Kind  Kind
	Text  string // source text
	Value string // Ident: unquoted name; otherwise Text
	Line  int    // 1-based line of the first byte
	Off   int
	End   int
}

// Is reports whether t is the given keyword (case-insensitive) or punctuation.
func (t Token) Is(s string) bool {
	switch t.Kind {
	case Word:
		return strings.EqualFold(t.Text, s)
	case Punct:
		return t.Text == s
	default:
		return false
	}
}

// IsName reports whether t is a name: a word or a quoted identifier.
func (t Token) IsName() bool { return t.Kind == Word || t.Kind == Ident }

// IsQuoted reports whether t is a single-quoted string literal (not a heredoc).
func (t Token) IsQuoted() bool { return t.Kind == String && strings.HasPrefix(t.Text, "'") }

// LexCode is Lex without the comments.
func LexCode(src string) []Token {
	toks := Lex(src)
	out := toks[:0:0]
	for _, t := range toks {
		if t.Kind != Comment {
			out = append(out, t)
		}
	}

	return out
}

// WithoutComments returns src with a space for each comment.
func WithoutComments(src string) string {
	var b strings.Builder
	at := 0
	for _, t := range Lex(src) {
		if t.Kind == Comment {
			b.WriteString(src[at:t.Off] + " ")
			at = t.End
		}
	}

	return b.String() + src[at:]
}

// Lex splits src into tokens, including comments. Unterminated strings, identifiers
// and comments extend to the end of the input.
func Lex(src string) []Token {
	l := lexer{src: src, line: 1}
	for l.pos < len(src) {
		l.next()
	}

	return l.out
}

type lexer struct {
	src  string
	pos  int
	line int
	out  []Token
}

func (l *lexer) emit(kind Kind, start, startLine int, value string) {
	text := l.src[start:l.pos]
	if value == "" {
		value = text
	}
	l.out = append(l.out, Token{Kind: kind, Text: text, Value: value, Line: startLine, Off: start, End: l.pos})
}

func (l *lexer) advance(n int) {
	end := min(l.pos+n, len(l.src))
	l.line += strings.Count(l.src[l.pos:end], "\n")
	l.pos = end
}

func (l *lexer) next() {
	start, startLine := l.pos, l.line
	rest := l.src[l.pos:]
	c := rest[0]

	switch {
	case c == ' ' || c == '\t' || c == '\n' || c == '\r':
		l.advance(1)
	case commentLen(rest) > 0:
		l.advance(commentLen(rest))
		l.emit(Comment, start, startLine, "")
	case c == '\'':
		l.advance(quotedLen(rest, '\''))
		l.emit(String, start, startLine, "")
	case c == '`' || c == '"':
		n := quotedLen(rest, c)
		l.advance(n)
		l.emit(Ident, start, startLine, Unquote(rest[:n]))
	case c == '$':
		if n := heredocLen(rest); n > 0 {
			l.advance(n)
			l.emit(String, start, startLine, "")

			return
		}
		l.advance(1)
		l.emit(Punct, start, startLine, "")
	case isWordStart(c):
		n := 1
		for n < len(rest) && isWordPart(rest[n]) {
			n++
		}
		l.advance(n)
		l.emit(Word, start, startLine, "")
	case c >= '0' && c <= '9':
		n := 1
		for n < len(rest) && (isWordPart(rest[n]) || rest[n] == '.') {
			n++
		}
		l.advance(n)
		l.emit(Number, start, startLine, "")
	default:
		l.advance(1)
		l.emit(Punct, start, startLine, "")
	}
}

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isWordPart(c byte) bool { return isWordStart(c) || (c >= '0' && c <= '9') || c == '$' }

// commentLen returns the length of a comment starting at s (-- ..., // ..., # ...,
// #!..., /* ... */), or 0. The server reads // as a comment to the end of the line
// (every release of the matrix, 25.3 too).
func commentLen(s string) int {
	switch {
	case strings.HasPrefix(s, "--") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "# ") ||
		strings.HasPrefix(s, "#!"):
		if n := strings.IndexByte(s, '\n'); n >= 0 {
			return n
		}

		return len(s)
	case strings.HasPrefix(s, "/*"):
		return blockCommentLen(s)
	default:
		return 0
	}
}

// blockCommentLen returns the length of a (possibly nested) /* */ comment.
func blockCommentLen(s string) int {
	n, _ := blockComment(s)

	return n
}

// blockComment returns the length of a (possibly nested) /* */ comment and whether it
// is closed before the end of s.
func blockComment(s string) (int, bool) {
	depth := 0
	for i := 0; i < len(s)-1; i++ {
		switch {
		case s[i] == '/' && s[i+1] == '*':
			depth++
			i++
		case s[i] == '*' && s[i+1] == '/':
			depth--
			i++
			if depth == 0 {
				return i + 1, true
			}
		}
	}

	return len(s), false
}

// quotedLen returns the length of a literal opened by q, honoring backslash escapes
// and doubled quotes.
func quotedLen(s string, q byte) int {
	n, _ := quoted(s, q)

	return n
}

// quoted returns the length of a literal opened by q and whether it is closed before
// the end of s.
func quoted(s string, q byte) (int, bool) {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case q:
			if i+1 < len(s) && s[i+1] == q {
				i++

				continue
			}

			return i + 1, true
		}
	}

	return len(s), false
}

// Unclosed returns the token of src that the end of the input cuts (a string, a quoted
// identifier, a heredoc or a block comment opened and never closed); false when there
// is none. Only the last token can be one: an unclosed token runs to the end.
func Unclosed(src string) (Token, bool) {
	toks := Lex(src)
	if len(toks) == 0 {
		return Token{}, false
	}
	t := toks[len(toks)-1]
	closed := true
	switch {
	case t.Kind == Comment && strings.HasPrefix(t.Text, "/*"):
		_, closed = blockComment(t.Text)
	case t.Kind == Ident || t.IsQuoted():
		_, closed = quoted(t.Text, t.Text[0])
	case t.Kind == String:
		tag := t.Text[:strings.IndexByte(t.Text[1:], '$')+2]
		closed = len(t.Text) >= 2*len(tag) && strings.HasSuffix(t.Text, tag)
	}

	return t, !closed
}

// heredocLen returns the length of a $tag$...$tag$ literal starting at s, or 0.
func heredocLen(s string) int {
	end := 1
	for end < len(s) && s[end] != '$' {
		if !isWordPart(s[end]) || s[end] == '$' {
			return 0
		}
		end++
	}
	if end >= len(s) {
		return 0
	}
	tag := s[:end+1]
	n := strings.Index(s[len(tag):], tag)
	if n < 0 {
		return len(s)
	}

	return len(tag) + n + len(tag)
}
