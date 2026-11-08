package sqlfile

import "strings"

// QuoteName returns an identifier in backquotes, escaped as the server prints it
// (formatQuery: `a\`b\\c`).
func QuoteName(name string) string { return "`" + nameEscaper.Replace(name) + "`" }

// QuoteString returns a single-quoted string literal, escaped as the server prints it.
func QuoteString(s string) string { return "'" + stringEscaper.Replace(s) + "'" }

var (
	nameEscaper   = strings.NewReplacer(`\`, `\\`, "`", "\\`", "\n", `\n`, "\t", `\t`, "\r", `\r`, "\x00", `\0`)
	stringEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\t", `\t`, "\r", `\r`, "\x00", `\0`)
)

// Unquote returns the value of a literal or identifier quoted with ', ` or ": the
// quotes removed, doubled quotes and backslash escapes resolved as the server reads
// them (\n, \t, \r, \0, \b, \f, \a, \v, \xHH; a backslash before another byte keeps
// the byte). An unterminated literal (the end of the source) loses only its opening
// quote.
func Unquote(s string) string {
	if s == "" {
		return s
	}
	q := s[0]
	if len(s) >= 2 && s[len(s)-1] == q {
		s = s[1 : len(s)-1]
	} else {
		s = s[1:]
	}
	if !strings.ContainsAny(s, `\`+string(q)) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s):
			c, n := unescape(s[i+1:])
			b.WriteByte(c)
			i += n
		case s[i] == q && i+1 < len(s) && s[i+1] == q:
			b.WriteByte(q)
			i++
		default:
			b.WriteByte(s[i])
		}
	}

	return b.String()
}

// unescape returns the byte of the escape sequence at the start of s (after the
// backslash) and its length.
func unescape(s string) (byte, int) {
	switch s[0] {
	case 'n':
		return '\n', 1
	case 't':
		return '\t', 1
	case 'r':
		return '\r', 1
	case '0':
		return 0, 1
	case 'b':
		return '\b', 1
	case 'f':
		return '\f', 1
	case 'a':
		return '\a', 1
	case 'v':
		return '\v', 1
	case 'x', 'X':
		if len(s) >= 3 && isHex(s[1]) && isHex(s[2]) {
			return hexValue(s[1])<<4 | hexValue(s[2]), 3
		}
	}

	return s[0], 1
}

func isHex(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }

func hexValue(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}
