package sqlfile

import "testing"

// Quoting is read back by the lexer as the same value, in the form formatQuery prints
// (checked on 25.5 and 26.10: `a\`b\\c`, 'a\nb\”).
func TestQuoteRoundTrip(t *testing.T) {
	for _, v := range []string{"", "a", "a`b\\c", "it's", "a\nb\t\r\x00", "``", `\'`} {
		// An empty identifier is not valid SQL (the lexer keeps the text as its value).
		if toks := Lex(QuoteName(v)); v != "" && (len(toks) != 1 || toks[0].Kind != Ident || toks[0].Value != v) {
			t.Errorf("QuoteName(%q) = %s lexes as %+v", v, QuoteName(v), toks)
		}
		if toks := Lex(QuoteString(v)); len(toks) != 1 || toks[0].Kind != String || stringValue(toks[0]) != v {
			t.Errorf("QuoteString(%q) = %s lexes as %+v", v, QuoteString(v), toks)
		}
	}
	if got := QuoteName("a`b\\c"); got != "`a\\`b\\\\c`" {
		t.Errorf("QuoteName: %s", got)
	}
	for lit, want := range map[string]string{
		`'a''b'`: "a'b", `'a\'b'`: "a'b", `'\x41\X4a\xZ'`: "AJxZ", `'\x4A\x4G'`: "Jx4G", `'\b\f\a\v\q'`: "\b\f\a\vq", "`a``b`": "a`b",
		`"a\"b"`: `a"b`, `'open`: "open",
	} {
		if got := Unquote(lit); got != want {
			t.Errorf("Unquote(%s) = %q, want %q", lit, got, want)
		}
	}
}
