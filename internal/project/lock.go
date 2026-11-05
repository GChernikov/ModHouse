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

// LockVersion is the format version of schema.lock written by this release.
const LockVersion = 2

// Lock is the content of <module>/schema.lock (docs/spec/MODULE_FORMAT.md): per schema
// object its kind and its canonical DDL.
type Lock struct {
	Version int `yaml:"version"`
	// ServerVersion is the version of the server that wrote the canonical DDL.
	ServerVersion string                `yaml:"server_version"`
	Objects       map[string]LockObject `yaml:"objects"`
}

// LockObject is one entry of schema.lock.
type LockObject struct {
	Kind string `yaml:"kind"`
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
	case l.Version != LockVersion:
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
		key := n
		if !plainKey.MatchString(n) {
			key = strconv.Quote(n)
		}
		fmt.Fprintf(&b, "  %s:\n    kind: %s\n    ddl:%s\n", key, o.Kind, block(o.DDL, "      "))
	}

	return []byte(b.String())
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
