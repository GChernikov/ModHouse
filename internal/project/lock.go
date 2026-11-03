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
const LockVersion = 1

// Lock is the content of <module>/schema.lock (docs/spec/MODULE_FORMAT.md): per schema
// object its kind and the hash of its normalised DDL.
type Lock struct {
	Version int                   `yaml:"version"`
	Objects map[string]LockObject `yaml:"objects"`
}

// LockObject is one entry of schema.lock.
type LockObject struct {
	Kind      string `yaml:"kind"`
	DDLSHA256 string `yaml:"ddl_sha256"` //nolint:tagliatelle // name fixed by docs/spec/MODULE_FORMAT.md
}

// ErrInvalidLock is returned for a schema.lock that cannot be read.
var ErrInvalidLock = errors.New("invalid schema.lock")

// ParseLock reads schema.lock.
func ParseLock(data []byte) (*Lock, error) {
	var l Lock
	if err := yaml.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLock, err)
	}
	if l.Version != LockVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrInvalidLock, l.Version)
	}
	if l.Objects == nil {
		l.Objects = map[string]LockObject{}
	}

	return &l, nil
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Marshal returns schema.lock with one line per object, sorted by name, so that a
// refresh produces a minimal diff.
func (l *Lock) Marshal() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "version: %d\nobjects:", LockVersion)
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
		fmt.Fprintf(&b, "  %s: {kind: %s, ddl_sha256: %q}\n", key, o.Kind, o.DDLSHA256)
	}

	return []byte(b.String())
}
