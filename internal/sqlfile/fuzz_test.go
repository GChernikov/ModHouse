package sqlfile

import (
	"strings"
	"testing"
)

// The fuzz tests of the text of SQL. `go test` runs their seeds and the inputs saved in
// testdata/fuzz; `go test -fuzz` (CI group full) searches for new ones.

// FuzzLex: every token is the text of the source at its offsets, in order, on the line
// its offset is on.
func FuzzLex(f *testing.F) {
	for _, s := range lexSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		end := 0
		for _, tok := range Lex(src) {
			if tok.Off < end || tok.End < tok.Off || tok.End > len(src) {
				t.Fatalf("token %q at [%d, %d) after %d in %d bytes", tok.Text, tok.Off, tok.End, end, len(src))
			}
			if src[tok.Off:tok.End] != tok.Text {
				t.Fatalf("token %q is not the source %q", tok.Text, src[tok.Off:tok.End])
			}
			if line := 1 + strings.Count(src[:tok.Off], "\n"); tok.Line != line {
				t.Fatalf("token %q on line %d, at offset %d of line %d", tok.Text, tok.Line, tok.Off, line)
			}
			end = tok.End
		}
	})
}

// FuzzSections: whatever comes before a `-- +modhouse down` that is lexed as a comment,
// no statement of Up reaches past it and no statement after it is in Up (up to a
// later up marker), so Down never runs as Up; MarkerErrors does not panic.
func FuzzSections(f *testing.F) {
	for _, s := range lexSeeds {
		f.Add(s, "DROP TABLE t;")
	}
	f.Add("-- +modhouse statement begin\nSELECT 1", "SELECT 2;")
	f.Add("-- +goose Up\nSELECT 1", "-- +modhouse up\nSELECT 3;")
	f.Fuzz(func(t *testing.T, up, down string) {
		const marker = "-- +modhouse down"
		src := up + "\n" + marker + "\n" + down
		at := 2 + strings.Count(up, "\n")
		MarkerErrors(src)
		seen, upAgain := false, len(src)
		for _, tok := range Lex(src) {
			switch {
			case tok.Kind != Comment:
			case !seen && tok.Line == at && strings.TrimSpace(tok.Text) == marker:
				seen = true
			case seen && ParseAnnotation(tok.Text) == AnnotationUp:
				upAgain = min(upAgain, tok.Line)
			}
		}
		if !seen {
			return // the marker is inside a literal or a comment of up
		}
		for _, st := range Statements(src) {
			if st.Section == Up && st.Line <= at && st.EndLine() >= at {
				t.Fatalf("statement of Up on lines %d–%d spans the down marker on line %d", st.Line, st.EndLine(), at)
			}
			if st.Section == Up && st.Line > at && st.Line < upAgain {
				t.Fatalf("statement on line %d after the down marker on line %d is in Up", st.Line, at)
			}
		}
	})
}

// FuzzScanRefs: the scan of references does not panic.
func FuzzScanRefs(f *testing.F) {
	for _, s := range lexSeeds {
		f.Add(s)
	}
	f.Add("CREATE MATERIALIZED VIEW mv TO t AS SELECT a FROM src WHERE x IN (u)")
	f.Add("CREATE DICTIONARY d (k UInt64) PRIMARY KEY k SOURCE(CLICKHOUSE(QUERY 'SELECT 1 FROM t')) " +
		"LAYOUT(FLAT()) LIFETIME(0)")
	f.Fuzz(func(_ *testing.T, src string) {
		ScanRefs(src)
	})
}

// FuzzRedactor: a value of 4 letters or digits or more, registered for a placeholder,
// is in no text the Redactor returns, and redacting twice changes nothing. Values are
// letters and digits so that none can be made of a placeholder and its neighbors
// (`${A}`), a case the Redactor accepts.
func FuzzRedactor(f *testing.F) {
	f.Add("abcd", "cdef", "x abcdef 'abcd' abcdabcd")
	f.Add("secret", "secretly", "secretlysecret")
	f.Fuzz(func(t *testing.T, a, b, s string) {
		a, b = alnum(a), alnum(b)
		var r Redactor
		r.Add("${A} ${B}", func(name string) (string, bool) {
			if name == "A" {
				return a, true
			}

			return b, true
		})
		got := r.Redact(s)
		for _, v := range []string{a, b} {
			if len(v) >= redactMin && strings.Contains(got, v) {
				t.Fatalf("Redact(%q) = %q shows %q", s, got, v)
			}
		}
		if again := r.Redact(got); again != got {
			t.Fatalf("Redact(%q) = %q, again %q", s, got, again)
		}
	})
}

// alnum maps s to lowercase letters and digits, keeping its length.
func alnum(s string) string {
	const set = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := []byte(s)
	for i, c := range b {
		b[i] = set[int(c)%len(set)]
	}

	return string(b)
}

var lexSeeds = []string{
	"",
	"SELECT 1;",
	"SELECT 'a;b''c', `x``y`, \"q\" -- c\n/* a /* b */ c; */ # d\n$$ h; $$ $t$ x $t$ 1.5e3;",
	"CREATE TABLE t (a UInt8) ENGINE = MergeTree ORDER BY a;\n-- +modhouse down\nDROP TABLE t;",
	"-- +modhouse statement begin\nSELECT 1; SELECT 2;\n-- +modhouse statement end\n",
	"SELECT '\\'' , 'unterminated",
	"/* unterminated",
	"SELECT ${VAR}, $1, $$",
}
