package ddl

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Sentinel is the value schema refresh gives a variable inside string literals, so that
// a dump maps it back to ${name} without guessing (docs/DESIGN.md, "Schema refresh").
// The end mark is lower case, which a name cannot contain: sentinels written next to
// each other ('${A}__${B}') stay apart.
func Sentinel(name string) string { return "__modhouse_" + name + "_end__" }

var sentinelRe = regexp.MustCompile(`__modhouse_([A-Z][A-Z0-9_]*?)_end__`)

// UnSentinel turns sentinels back into ${NAME} placeholders.
func UnSentinel(ddl string) string { return sentinelRe.ReplaceAllString(ddl, "$${$1}") }

// Bindings tie what the server cannot give back as a placeholder to the source SQL of
// an object: a setting written as name = ${VAR} outside string literals (a sentinel
// would not parse), and the literal after PASSWORD (the server shows '[HIDDEN]').
type Bindings struct {
	// Settings maps a setting name to its variable; "" when the sources bind it to
	// different variables.
	Settings map[string]string
	// Password is the literal after PASSWORD when the sources have exactly one.
	Password string
	// Empty: a source creates the refreshable view with EMPTY, which the server drops
	// from SHOW CREATE (GUESSES 38).
	Empty bool
}

var (
	boundSettingRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*=\s*\$\{([A-Z][A-Z0-9_]*)\}`)
	settingRe      = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)(\s*=\s*)([^\s,()';]+)`)
)

// SourceBindings collects the bindings of raw SQL sources (placeholders not expanded).
func SourceBindings(sources ...string) Bindings {
	b := Bindings{Settings: map[string]string{}}
	passwords := map[string]bool{}
	for _, src := range sources {
		for _, m := range boundSettingRe.FindAllStringSubmatch(blank(src), -1) {
			if v, ok := b.Settings[m[1]]; ok && v != m[2] {
				b.Settings[m[1]] = ""

				continue
			}
			b.Settings[m[1]] = m[2]
		}
		if sc := sqlfile.ScanRefs(src); sc.Refresh && sc.Empty {
			b.Empty = true
		}
		toks := words(sqlfile.Lex(src))
		for i, t := range toks {
			if t.Is("PASSWORD") && i+1 < len(toks) && toks[i+1].Kind == sqlfile.String {
				passwords[toks[i+1].Text] = true
			}
		}
	}
	if len(passwords) == 1 {
		for p := range passwords {
			b.Password = p
		}
	}

	return b
}

// Apply writes ${VAR} for the value of every bound setting equal to the value of its
// variable, and the bound literal for PASSWORD '[HIDDEN]'.
func (b Bindings) Apply(ddl string, lookup envsub.Lookup) string {
	var edits []edit
	for _, m := range settingRe.FindAllStringSubmatchIndex(blank(ddl), -1) {
		name, value := ddl[m[2]:m[3]], ddl[m[6]:m[7]]
		if v := b.Settings[name]; v != "" {
			if val, ok := lookup(v); ok && val == value {
				edits = append(edits, edit{m[6], m[7], "${" + v + "}"})
			}
		}
	}
	if b.Password != "" {
		for _, t := range hiddenPasswords(ddl) {
			edits = append(edits, edit{t.Off, t.End, b.Password})
		}
	}
	if sc := sqlfile.ScanRefs(ddl); b.Empty && sc.Refresh && !sc.Empty {
		if at := sqlfile.QueryAt(ddl); at >= 0 {
			edits = append(edits, edit{at, at, "EMPTY "})
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.off, b.off) })

	return apply(ddl, edits)
}

// Restore is a place of a dumped file where a placeholder must be written by hand.
type Restore struct {
	Line   int    `json:"line"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
}

// Restores lists what Apply left: PASSWORD '[HIDDEN]', and a setting bound anywhere in
// the project (project) whose value equals the value of its variable.
func Restores(ddl string, project Bindings, lookup envsub.Lookup) []Restore {
	var out []Restore
	add := func(off int, reason string) {
		out = append(out, Restore{Line: 1 + strings.Count(ddl[:off], "\n"), Text: lineAt(ddl, off), Reason: reason})
	}
	for _, m := range settingRe.FindAllStringSubmatchIndex(blank(ddl), -1) {
		name, value := ddl[m[2]:m[3]], ddl[m[6]:m[7]]
		if v := project.Settings[name]; v != "" {
			if val, ok := lookup(v); ok && val == value {
				add(m[0], "the value of ${"+v+"}? a variable outside string literals is dumped as its value")
			}
		}
	}
	for _, t := range hiddenPasswords(ddl) {
		add(t.Off, "the server never shows passwords: write the placeholder")
	}

	return out
}

// hiddenPasswords returns the '[HIDDEN]' literals after PASSWORD.
func hiddenPasswords(ddl string) []sqlfile.Token {
	var out []sqlfile.Token
	toks := words(sqlfile.Lex(ddl))
	for i, t := range toks {
		if t.Is("PASSWORD") && i+1 < len(toks) && toks[i+1].Text == PasswordPlaceholder {
			out = append(out, toks[i+1])
		}
	}

	return out
}

// blank replaces single-quoted literals and comments by spaces, keeping offsets.
func blank(src string) string {
	b := []byte(src)
	for _, t := range sqlfile.Lex(src) {
		if t.Kind == sqlfile.Comment || (t.Kind == sqlfile.String && strings.HasPrefix(t.Text, "'")) {
			for i := t.Off; i < t.End; i++ {
				if b[i] != '\n' {
					b[i] = ' '
				}
			}
		}
	}

	return string(b)
}

func lineAt(s string, off int) string {
	start := strings.LastIndexByte(s[:off], '\n') + 1
	end := strings.IndexByte(s[off:], '\n')
	if end < 0 {
		return strings.TrimSpace(s[start:])
	}

	return strings.TrimSpace(s[start : off+end])
}
