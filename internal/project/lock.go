package project

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// LockVersion is the format version of schema.lock written by this release. Version 2
// (without class and after) is still read.
const LockVersion = 3

// Lock is the content of <module>/schema.lock (docs/spec/MODULE_FORMAT.md): per schema
// object its kind, order class, references and canonical DDL.
type Lock struct {
	Version int `yaml:"version"`
	// ServerVersion is the version of the server that wrote the canonical DDL.
	ServerVersion string                `yaml:"server_version"`
	Objects       map[string]LockObject `yaml:"objects"`
}

// LockObject is one entry of schema.lock.
type LockObject struct {
	Kind string `yaml:"kind"`
	// Class is the order class: passive, trigger or initiator (docs/DESIGN.md, "Order").
	Class string `yaml:"class,omitempty"`
	// After maps every object the object references to the kind of reference (ref,
	// fires_on, to, dict, …); objects of another database as db.name.
	After map[string]string `yaml:"after,omitempty"`
	// DDL is the canonical DDL; values of dump.vars and dump.replace rules are ${NAME}
	// placeholders, a literal ${ is written $${.
	DDL string `yaml:"ddl"`
}

// ErrInvalidLock is returned for a schema.lock that cannot be read.
var ErrInvalidLock = errors.New("invalid schema.lock")

// ParseLock reads schema.lock.
func ParseLock(data []byte) (*Lock, error) {
	var l Lock
	if err := yaml.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLock, err)
	}
	switch {
	case l.Version == 1:
		return nil, fmt.Errorf("%w: version 1 (DDL hashes) is no longer read; regenerate it with "+
			"`modhouse schema refresh`", ErrInvalidLock)
	case l.Version != LockVersion && l.Version != 2:
		return nil, fmt.Errorf("%w: unsupported version %d", ErrInvalidLock, l.Version)
	}
	if l.Objects == nil {
		l.Objects = map[string]LockObject{}
	}

	return &l, nil
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Marshal returns schema.lock sorted by object name with the DDL as literal blocks, so
// that a refresh shows changed lines of changed objects only.
func (l *Lock) Marshal() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "version: %d\n", LockVersion)
	if l.ServerVersion != "" {
		fmt.Fprintf(&b, "server_version: %s\n", strconv.Quote(l.ServerVersion))
	}
	b.WriteString("objects:")
	if len(l.Objects) == 0 {
		b.WriteString(" {}")
	}
	b.WriteString("\n")
	names := make([]string, 0, len(l.Objects))
	for n := range l.Objects {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		o := l.Objects[n]
		key := scalar(n)
		fmt.Fprintf(&b, "  %s:\n    kind: %s\n", key, o.Kind)
		if o.Class != "" {
			fmt.Fprintf(&b, "    class: %s\n", o.Class)
		}
		if len(o.After) > 0 {
			fmt.Fprintf(&b, "    after: %s\n", flowMap(o.After))
		}
		fmt.Fprintf(&b, "    ddl:%s\n", block(o.DDL, "      "))
	}

	return []byte(b.String())
}

// flowMap returns m as a YAML flow mapping sorted by key: {a: ref, b: dict}.
func flowMap(m map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = scalar(k) + ": " + scalar(m[k])
	}

	return "{" + strings.Join(parts, ", ") + "}"
}

// scalar returns s plain when it is a simple name, otherwise quoted.
func scalar(s string) string {
	if plainKey.MatchString(s) {
		return s
	}

	return strconv.Quote(s)
}

// block returns s as a YAML literal block indented by indent, or as a quoted scalar
// when a literal block cannot hold it exactly.
func block(s, indent string) string {
	literal := s != "" && !strings.HasPrefix(s, " ") && !strings.HasSuffix(s, "\n")
	for line := range strings.SplitSeq(s, "\n") {
		literal = literal && !strings.HasSuffix(line, " ")
	}
	for _, r := range s {
		literal = literal && (r == '\n' || r >= ' ') && r != 0x7f && r != '\ufeff'
	}
	if !literal {
		out, err := yaml.Marshal(s)
		if err == nil && !strings.Contains(strings.TrimSuffix(string(out), "\n"), "\n") {
			return " " + strings.TrimSuffix(string(out), "\n")
		}

		return " " + strconv.Quote(s)
	}

	return " |-\n" + indent + strings.ReplaceAll(s, "\n", "\n"+indent)
}
