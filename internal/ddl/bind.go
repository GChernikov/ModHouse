package ddl

import (
	"maps"
	"slices"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// BindError is a place the history of an object writes a placeholder to that its DDL
// does not show: the server has no such setting, argument or key, or shows it elsewhere.
type BindError struct {
	Address string
}

func (e *BindError) Error() string {
	return "the server shows no " + e.Address + " where the statement writes a placeholder"
}

// Code is the code of the error (errcode).
func (*BindError) Code() string { return "project_invalid" }

// Bind returns target, one statement (a file dumped from the server, the canonical DDL of
// a lock entry), with the value at each place of bound (sqlfile.Places, by address)
// replaced by the text bound gives: the placeholder the history wrote there last
// (docs/DESIGN.md, "Schema refresh"). Nothing is compared with a value: the address
// alone tells where. With mask, a place whose value target masks as a whole keeps it
// (masked).
func Bind(target string, bound map[string]string, mask bool) (string, *BindError) {
	if len(bound) == 0 {
		return target, nil
	}
	places := make(map[string]sqlfile.Place)
	if sts := sqlfile.Statements(target); len(sts) > 0 {
		for _, p := range sqlfile.Places(sts[0]) {
			places[p.Address] = p
		}
	}
	edits := make([]edit, 0, len(bound))
	for _, a := range slices.Sorted(maps.Keys(bound)) {
		p, ok := places[a]
		if !ok {
			return "", &BindError{Address: a}
		}
		if mask && masked(target[p.Off:p.End]) {
			continue
		}
		edits = append(edits, edit{p.Off, p.End, bound[a]})
	}
	slices.SortFunc(edits, func(a, b edit) int { return a.off - b.off })

	return apply(target, edits), nil
}

// masked reports whether the value of a place of a lock entry is one canonical DDL hides
// as a whole: a password the server hides ('[HIDDEN]', which a lock keeps, so that
// comparing needs no secret), a placeholder of Normalise. A value hidden in part, as a
// URL with its credentials redacted, gets the placeholder: its visible part is compared.
func masked(v string) bool {
	return v == PasswordPlaceholder || v == PathPlaceholder || v == ReplicaPlaceholder || v == DBPlaceholder
}

// unmark returns text with each marker token replaced by the text it stands for.
func unmark(text string, markers map[string]string) string {
	var edits []edit
	for _, t := range sqlfile.LexCode(text) {
		if s, ok := markers[t.Text]; ok {
			edits = append(edits, edit{t.Off, t.End, s})
		}
	}

	return apply(text, edits)
}
