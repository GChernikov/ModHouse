package sqlfile

import (
	"fmt"
	"slices"
	"strings"
)

// The families of section markers (docs/spec/MODULE_FORMAT.md, "Migration files"):
// `-- +modhouse up` is the format of a project, `-- +goose Up` is still read so that
// files taken over from goose keep their checksums.
const (
	familyModhouse = "+modhouse"
	familyGoose    = "+goose"
	wordStatement  = "statement"
)

// modhouseWords are the words a `-- +modhouse` comment may start with: the sections
// and blocks, and the annotations read elsewhere (alias, breaking, allow).
var modhouseWords = map[string]bool{
	"up": true, "down": true, "statement": true, "alias": true, "breaking": true, "allow": true,
}

// gooseWords are the annotations of goose (its case is free, as in goose).
var gooseWords = map[string]Annotation{
	"up": AnnotationUp, "down": AnnotationDown, "statementbegin": AnnotationStatementBegin,
	"statementend": AnnotationStatementEnd, "envsub": AnnotationEnvsub, "no": AnnotationNoTransaction,
}

// ParseAnnotation returns the section or block annotation of a comment token text: of
// `-- +modhouse up|down|statement begin|statement end` or of a goose annotation ("" for
// any other comment, an annotation such as alias included).
func ParseAnnotation(comment string) Annotation {
	a, _ := parseMarker(comment)

	return a
}

// parseMarker returns the annotation of a well-formed line comment and its family.
func parseMarker(comment string) (Annotation, string) {
	rest, ok := strings.CutPrefix(comment, "--")
	if !ok {
		return "", ""
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return "", ""
	}
	switch fields[0] {
	case familyGoose:
		return gooseWords[strings.ToLower(fields[1])], familyGoose
	case familyModhouse:
		switch w := strings.ToLower(fields[1]); {
		case w == "up":
			return AnnotationUp, familyModhouse
		case w == "down":
			return AnnotationDown, familyModhouse
		case w == wordStatement && len(fields) > 2 && strings.EqualFold(fields[2], "begin"):
			return AnnotationStatementBegin, familyModhouse
		case w == wordStatement && len(fields) > 2 && strings.EqualFold(fields[2], "end"):
			return AnnotationStatementEnd, familyModhouse
		}
	}

	return "", ""
}

// Allow is an exception: `-- +modhouse allow <rule>[, <rule>…]: <reason>` before a
// statement says that the rules are not checked on it, and why.
type Allow struct {
	Rules  []string
	Reason string
	Line   int
}

// ParseAllow reads an exception from a comment token; false when it is not one. A
// missing reason leaves Reason empty and a missing colon leaves Rules empty: the rule
// section_markers reports both.
func ParseAllow(t Token) (Allow, bool) {
	if t.Kind != Comment {
		return Allow{}, false
	}
	body, line := commentBody(t.Text)
	fields := strings.Fields(body)
	if !line || len(fields) < 2 || fields[0] != familyModhouse || !strings.EqualFold(fields[1], wordAllow) {
		return Allow{}, false
	}
	_, rest, _ := strings.Cut(body, fields[1])
	names, reason, ok := strings.Cut(rest, ":")
	a := Allow{Line: t.Line, Reason: strings.TrimSpace(reason)}
	if !ok {
		return a, true
	}
	for n := range strings.SplitSeq(names, ",") {
		if n = strings.TrimSpace(n); n != "" {
			a.Rules = append(a.Rules, n)
		}
	}

	return a, true
}

const wordAllow = "allow"

// MarkerError is a malformed section marker of a SQL file: run as written, the statements
// of Down could run as Up.
type MarkerError struct {
	Line    int
	Message string
}

// MarkerErrors checks the section markers of a SQL file: the words after +modhouse and
// +goose, the case of the tool's name, a space after +, the kind of comment, a comment of
// only the two words `goose down`, the two families in one file and the blocks of
// statements. Ordinary text that merely contains these words is left alone.
func MarkerErrors(src string) []MarkerError {
	var (
		out     []MarkerError
		family  string // of the first section marker
		inBlock bool
		blockAt int
	)
	for _, t := range Lex(src) {
		if t.Kind != Comment {
			continue
		}
		if msg := malformed(t.Text); msg != "" {
			out = append(out, MarkerError{Line: t.Line, Message: msg})

			continue
		}
		a, fam := parseMarker(t.Text)
		if a == "" || a == AnnotationEnvsub || a == AnnotationNoTransaction {
			continue
		}
		switch {
		case family == "":
			family = fam
		case fam != family:
			out = append(out, MarkerError{Line: t.Line, Message: fmt.Sprintf(
				"%s marker in a file of %s markers: use one family in a file", fam, family)})
		}
		switch a {
		case AnnotationStatementBegin:
			if inBlock {
				out = append(out, MarkerError{
					Line: t.Line, Message: "statement begin inside a block: end the block first",
				})
			}
			inBlock, blockAt = true, t.Line
		case AnnotationStatementEnd:
			if !inBlock {
				out = append(out, MarkerError{Line: t.Line, Message: "statement end without statement begin"})
			}
			inBlock = false
		case AnnotationUp, AnnotationDown:
			if inBlock {
				out = append(out, MarkerError{
					Line: t.Line, Message: "a section marker inside a block: end the block first",
				})
			}
		}
	}
	if inBlock {
		out = append(out, MarkerError{Line: blockAt, Message: "statement begin without statement end"})
	}

	return out
}

// malformed returns why a comment is a malformed marker, "" when it is a well-formed
// marker or ordinary text.
func malformed(comment string) string {
	body, line := commentBody(comment)
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return ""
	}
	first := fields[0]
	tool := strings.ToLower(strings.TrimPrefix(first, "+"))
	isTool := tool == "goose" || tool == "modhouse"
	switch {
	case strings.HasPrefix(first, "+") && isTool && !line:
		return fmt.Sprintf("marker in a %s comment: write it as a line comment, -- +%s", kindOf(comment), tool)
	case first == "+" && len(fields) > 1 && isToolWord(fields[1]):
		return "a space after +: write -- +" + strings.ToLower(fields[1])
	case strings.HasPrefix(first, "+") && isTool && first != "+"+tool:
		return fmt.Sprintf("%s: write -- +%s in lower case", first, tool)
	case first == familyGoose:
		if len(fields) < 2 {
			return "-- +goose without a word: want Up, Down, StatementBegin or StatementEnd"
		}
		if _, ok := gooseWords[strings.ToLower(fields[1])]; !ok {
			return fmt.Sprintf("unknown goose annotation %q: want Up, Down, StatementBegin or StatementEnd", fields[1])
		}
	case first == familyModhouse:
		return modhouseMalformed(fields[1:])
	case len(fields) == 2 && isTool && !strings.HasPrefix(first, "+") && isSectionWord(fields[1]):
		return fmt.Sprintf("%q is not a marker: write -- +%s %s", strings.Join(fields, " "), tool,
			strings.ToLower(fields[1]))
	}

	return ""
}

func modhouseMalformed(words []string) string {
	const want = "want up, down, statement begin, statement end, alias, breaking or allow"
	if len(words) == 0 {
		return "-- +modhouse without a word: " + want
	}
	w := strings.ToLower(words[0])
	if !modhouseWords[w] {
		return fmt.Sprintf("unknown annotation -- +modhouse %s: %s", words[0], want)
	}
	if w == wordStatement && (len(words) < 2 ||
		!strings.EqualFold(words[1], "begin") && !strings.EqualFold(words[1], "end")) {
		return "-- +modhouse statement: want statement begin or statement end"
	}

	return ""
}

// commentBody returns the text of a comment without its delimiters and whether it is a
// line comment written with --.
func commentBody(comment string) (string, bool) {
	switch {
	case strings.HasPrefix(comment, "--"):
		return comment[2:], true
	case strings.HasPrefix(comment, "/*"):
		return strings.TrimSuffix(comment[2:], "*/"), false
	case strings.HasPrefix(comment, "//"):
		return comment[2:], false
	case strings.HasPrefix(comment, "#!"):
		return comment[2:], false
	case strings.HasPrefix(comment, "#"):
		return comment[1:], false
	}

	return comment, false
}

func kindOf(comment string) string {
	switch {
	case strings.HasPrefix(comment, "/*"):
		return "/* */"
	case strings.HasPrefix(comment, "//"):
		return "//"
	default:
		return "#"
	}
}

func isToolWord(w string) bool {
	w = strings.ToLower(w)

	return w == "goose" || w == "modhouse"
}

func isSectionWord(w string) bool {
	switch strings.ToLower(w) {
	case "up", "down", "statementbegin", "statementend":
		return true
	}

	return false
}

// SameStatements reports whether two versions of a migration differ only cosmetically:
// the statements of Up and of Down are equal token by token (comments, whitespace and
// the family of the section markers aside) and no annotation such as `-- +modhouse
// alias` changed; an exception (allow) is cosmetic (docs/spec/MODULE_FORMAT.md,
// "Versioned migrations").
func SameStatements(a, b string) bool {
	sa, sb := Statements(a), Statements(b)
	if len(sa) != len(sb) || !slices.Equal(annotations(a), annotations(b)) {
		return false
	}
	for i := range sa {
		if sa[i].Section != sb[i].Section || len(sa[i].Tokens) != len(sb[i].Tokens) {
			return false
		}
		for j, t := range sa[i].Tokens {
			if t.Text != sb[i].Tokens[j].Text {
				return false
			}
		}
	}

	return true
}

// annotations are the `-- +modhouse` comments that are not section markers (alias,
// breaking), with their words normalized. An exception (allow) changes nothing that
// runs: adding one to an applied migration is cosmetic.
func annotations(src string) []string {
	var out []string
	for _, t := range Lex(src) {
		if t.Kind != Comment {
			continue
		}
		if a, _ := parseMarker(t.Text); a != "" {
			continue
		}
		body, line := commentBody(t.Text)
		if _, allow := ParseAllow(t); allow {
			continue
		}
		if fields := strings.Fields(body); line && len(fields) > 0 && fields[0] == familyModhouse {
			out = append(out, strings.Join(fields, " "))
		}
	}

	return out
}
