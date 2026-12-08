package sqlfile

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/errcode"
)

// Checksum is the SHA-256 of the raw file bytes, before any processing.
func Checksum(raw []byte) string {
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:])
}

// Prepare turns a raw SQL file into the text the statements are executed from
// (docs/spec/MODULE_FORMAT.md, "SQL file processing"): ${NAME} placeholders are
// substituted via lookup, $${ becomes ${; inside a string literal the value is escaped
// (Expand). Line numbers stay as in the file unless a value has a line break.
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

	return src, nil
}

const codeExpansionRefused = "refresh_refused"

var (
	errExpansionStatements = errcode.New(codeExpansionRefused, "variable substitution changes the number of Up statements")
	errExpansionKind       = errcode.New(codeExpansionRefused, "variable substitution changes the statement kind")
	errExpansionPlaces     = errcode.New(codeExpansionRefused, "variable substitution changes DDL parameter addresses")
	errExpansionDDL        = errcode.New(codeExpansionRefused, "variable substitution changes DDL targets or commands")
)

// CheckRefreshExpansion ensures that lexical history sees the same statement
// boundaries, DDL targets, commands and parameterizable addresses as the SQL
// actually executed. The configured database variable may name the scratch
// database. This is a lexical guard, not semantic comparison of data expressions.
func CheckRefreshExpansion(raw, expanded, databaseVar, database string) error {
	if raw == expanded {
		return nil
	}
	up := func(src string) []Statement {
		return slices.DeleteFunc(Statements(src), func(s Statement) bool { return s.Section != Up })
	}
	before, after := up(raw), up(expanded)
	if len(before) != len(after) {
		return errExpansionStatements
	}
	for i, s := range before {
		if s.Keyword(0) != after[i].Keyword(0) {
			return fmt.Errorf("line %d: %w", s.Line, errExpansionKind)
		}
		if !sameDDLShape(s, after[i], databaseVar, database) {
			return fmt.Errorf("line %d: %w", s.Line, errExpansionDDL)
		}
		if !slices.EqualFunc(Places(s), Places(after[i]), func(a, b Place) bool {
			return a.Address == b.Address
		}) {
			return fmt.Errorf("line %d: %w", s.Line, errExpansionPlaces)
		}
	}
	return nil
}

// sameDDLShape checks the DDL operations that History follows, not DML targets.
func sameDDLShape(a, b Statement, databaseVar, database string) bool {
	switch a.Keyword(0) {
	case kwCreate, kwDrop, kwAttach, kwDetach, kwRename, kwExchange, kwReplace, kwAlter:
	default:
		return true
	}
	if !slices.EqualFunc(Changes(a), Changes(b), func(x, y Name) bool {
		if databaseVar != "" && x.Database == "${"+databaseVar+"}" {
			x.Database = database
		}
		return x == y
	}) {
		return false
	}
	return slices.EqualFunc(Commands(a), Commands(b), func(x, y [2]int) bool {
		return a.Keyword(x[0]) == b.Keyword(y[0]) && a.Keyword(x[0]+1) == b.Keyword(y[0]+1)
	})
}

// HasDown reports whether the file has a Down section with at least one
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

// Redactor hides the values of variables in text that comes from the server: its errors
// often repeat the statement, and they reach the log and the failed events of the
// journal (SQL modhouse shows itself is shown from the source, placeholders as written).
// Every value Prepare substituted in a file the Redactor saw (Add) becomes its
// placeholder wherever it occurs, as is and escaped as in a literal (once and twice):
// hiding a part of a name too is harmless, missing a secret glued to other text is not.
// Values shorter than redactMin are left: masking them would garble more than it hides.
// Safe for concurrent use; the zero value is ready.
type Redactor struct {
	mu       sync.Mutex
	values   map[string]string // value → placeholder
	replacer *strings.Replacer // nil after Add
}

// redactMin is the length from which a value is hidden.
const redactMin = 4

// Add registers the values of the placeholders of a raw file.
func (r *Redactor) Add(raw string, lookup envsub.Lookup) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range envsub.Scan(raw) {
		v, ok := lookup(p.Name)
		if !p.Valid || !ok || len(v) < redactMin {
			continue
		}
		if r.values == nil {
			r.values = make(map[string]string)
		}
		once := literalEscaper.Replace(v)
		for _, s := range []string{v, once, literalEscaper.Replace(once)} {
			if _, seen := r.values[s]; !seen {
				r.values[s] = p.Text()
				r.replacer = nil
			}
		}
	}
}

// Wrap returns err with the registered values hidden in its text (the server often
// repeats the statement); errors.Is and errors.As see err. Nil stays nil.
func (r *Redactor) Wrap(err error) error {
	if err == nil {
		return nil
	}

	return &redacted{err: err, redact: r}
}

// redacted is an error with the values of a Redactor hidden in its text.
type redacted struct {
	err    error
	redact *Redactor
}

func (e *redacted) Error() string { return e.redact.Redact(e.err.Error()) }

func (e *redacted) Unwrap() error { return e.err }

// Redact returns s with the registered values replaced by their placeholders, the
// longest first.
func (r *Redactor) Redact(s string) string {
	if r == nil {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.values) == 0 {
		return s
	}
	if r.replacer == nil {
		values := slices.SortedFunc(maps.Keys(r.values), func(a, b string) int {
			return cmp.Or(len(b)-len(a), strings.Compare(a, b))
		})
		pairs := make([]string, 0, 2*len(values))
		for _, v := range values {
			pairs = append(pairs, v, r.values[v])
		}
		r.replacer = strings.NewReplacer(pairs...)
	}

	return r.replacer.Replace(s)
}
