// Package envsub finds and substitutes ${NAME} placeholders.
//
// Syntax (docs/spec/MODULE_FORMAT.md, "SQL file processing"):
//
//   - ${NAME} is a placeholder when NAME is one or more components separated by dots,
//     each of letters (either case), digits, _ and escapes -XX (a byte in upper-case
//     hex): ${CH_DB}, ${shop.orders_kafka.setting.kafka_broker_list};
//   - $${ is an escape and produces a literal ${;
//   - any other ${...} (a default value, a space, unterminated) is malformed.
package envsub

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var namePattern = regexp.MustCompile(`^(?:[A-Za-z0-9_]|-[0-9A-F]{2})+(?:\.(?:[A-Za-z0-9_]|-[0-9A-F]{2})+)*$`)

// ValidName reports whether name may be used in a placeholder.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// NameRule says what a name of a variable is, for messages.
const NameRule = "components separated by dots, of letters, digits, _ and -XX (a byte in hex)"

// Name joins parts, the names of a module, an object and the components of the address
// of a place (none empty), into the name of a variable, each part a component: a letter,
// a digit and _ stay, any other byte (a dot, a space, -) is -XX, its value in upper-case
// hex. Different parts give different names, and so do different lists of parts.
func Name(parts ...string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('.')
		}
		for j := range len(p) {
			c := p[j]
			if c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "-%02X", c)
			}
		}
	}

	return b.String()
}

// Parts returns the parts of which Name made name.
func Parts(name string) []string {
	parts := strings.Split(name, ".")
	for i, p := range parts {
		var b []byte
		for j := 0; j < len(p); j++ {
			if p[j] == '-' && j+2 < len(p) {
				if n, err := strconv.ParseUint(p[j+1:j+3], 16, 8); err == nil {
					b = append(b, byte(n))
					j += 2

					continue
				}
			}
			b = append(b, p[j])
		}
		parts[i] = string(b)
	}

	return parts
}

// Placeholder is one ${...} occurrence.
type Placeholder struct {
	Name string // text between the braces
	Line int    // 1-based
	// Valid is false for malformed placeholders; Name then holds the raw text.
	Valid bool
}

// Text is the placeholder as written: ${NAME}, or the raw text of an unterminated one.
func (p Placeholder) Text() string {
	if strings.HasPrefix(p.Name, "${") {
		return p.Name
	}

	return "${" + p.Name + "}"
}

// Scan returns all placeholders in src in order of appearance. Escaped $${ are skipped.
func Scan(src string) []Placeholder {
	var out []Placeholder
	walk(src, func(string) {}, func(p Placeholder, _ int) { out = append(out, p) })

	return out
}

// Located is a placeholder with the offset of its $ in the source.
type Located struct {
	Placeholder
	Off int
}

// ScanAt is Scan with the offset of each placeholder.
func ScanAt(src string) []Located {
	var out []Located
	walk(src, func(string) {}, func(p Placeholder, off int) { out = append(out, Located{Placeholder: p, Off: off}) })

	return out
}

// walk splits src into literal text (with $${ already unescaped) and placeholders.
// The offset passed with a placeholder is the index of its $ in src.
func walk(src string, text func(string), placeholder func(Placeholder, int)) {
	line := 1
	last := 0
	for i := 0; i < len(src); i++ {
		switch {
		case src[i] == '\n':
			line++
		case strings.HasPrefix(src[i:], "$${"):
			text(src[last:i] + "${")
			i += 2
			last = i + 1
		case strings.HasPrefix(src[i:], "${"):
			text(src[last:i])
			end := strings.IndexAny(src[i+2:], "}\n")
			if end < 0 || src[i+2+end] == '\n' {
				placeholder(Placeholder{Name: unterminated(src[i:]), Line: line}, i)
				last = i
				i++

				continue
			}
			name := src[i+2 : i+2+end]
			placeholder(Placeholder{Name: name, Line: line, Valid: ValidName(name)}, i)
			i += 2 + end
			last = i + 1
		}
	}
	text(src[last:])
}

func unterminated(s string) string {
	if n := strings.IndexByte(s, '\n'); n >= 0 {
		s = s[:n]
	}
	const maxLen = 40
	if len(s) > maxLen {
		s = s[:maxLen]
	}

	return s
}

// Lookup returns the value of a variable and whether it is defined.
type Lookup func(name string) (string, bool)

// Error describes a placeholder that cannot be substituted.
type Error struct {
	Name      string
	Line      int
	Malformed bool
}

func (e *Error) Error() string {
	if e.Malformed {
		return fmt.Sprintf("line %d: malformed placeholder %s: a name is %s", e.Line,
			Placeholder{Name: e.Name}.Text(), NameRule)
	}

	return fmt.Sprintf("line %d: variable ${%s} is not defined", e.Line, e.Name)
}

// Code is the code of the error (errcode).
func (*Error) Code() string { return "config_invalid" }

// Expand substitutes every placeholder in src using lookup and turns $${ into ${.
// All malformed and undefined placeholders are reported together; an unterminated
// placeholder is reported as malformed and kept as text.
func Expand(src string, lookup Lookup) (string, error) {
	return ExpandAt(src, func(name string, _ int) (string, bool) { return lookup(name) })
}

// ExpandAt is Expand with a lookup that also gets the offset of the placeholder in src
// (e.g. to substitute differently inside string literals).
func ExpandAt(src string, lookup func(name string, off int) (string, bool)) (string, error) {
	var (
		b    strings.Builder
		errs []error
	)
	b.Grow(len(src))
	walk(src, func(s string) { b.WriteString(s) }, func(p Placeholder, off int) {
		switch v, ok := lookup(p.Name, off); {
		case !p.Valid:
			errs = append(errs, &Error{Name: p.Name, Line: p.Line, Malformed: true})
		case !ok:
			errs = append(errs, &Error{Name: p.Name, Line: p.Line})
		default:
			b.WriteString(v)
		}
	})

	return b.String(), errors.Join(errs...)
}

// MapLookup returns a Lookup backed by a map: the variables of the tests of the packages
// that substitute placeholders (envsub, sqlfile, ddl, rules).
func MapLookup(m map[string]string) Lookup {
	return func(name string) (string, bool) {
		v, ok := m[name]

		return v, ok
	}
}
