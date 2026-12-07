package ddl

import (
	"context"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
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

// masked reports whether the value of a place of a lock entry is one canonical DDL hides
// as a whole: a password the server hides ('[HIDDEN]', which a lock keeps, so that
// comparing needs no secret), a placeholder of Normalise. A value hidden in part, as a
// URL with its credentials redacted, gets the placeholder: its visible part is compared.
func masked(v string) bool {
	return v == PasswordPlaceholder || v == PathPlaceholder || v == ReplicaPlaceholder || v == DBPlaceholder
}

// LockEntry returns the lock entry of an object: entry, its canonical DDL (LockDDL), with
// the placeholders the history wrote at its places (Bind, masked values kept), formatted
// as canonical DDL: each placeholder is a marker while the server formats the entry (a
// string literal for a literal with a placeholder, a number for a bare one, as in
// INTERVAL ${N} DAY), and its text again after.
func LockEntry(ctx context.Context, k *Canonicalizer, entry string, bound map[string]string) (string, error) {
	b, err := Bind(entry, bound, true)
	if err != nil || b == entry {
		return b, err
	}
	marked, markers := markPlaceholders(b)
	c, err := k.Canonical(ctx, strings.ReplaceAll(marked, "$${", "${"))
	if err != nil {
		return "", err
	}

	return unmark(LockDDL(c), markers), nil
}

// markPlaceholders returns text with a marker in place of each string literal with a
// placeholder and of each bare placeholder, and the text each marker stands for. A
// marker occurs nowhere in text.
func markPlaceholders(text string) (string, map[string]string) {
	prefix := "modhouse_placeholder_"
	for strings.Contains(text, prefix) {
		prefix += "x_"
	}
	base := 9137000000000000
	for strings.Contains(text, strconv.Itoa(base/1000)) {
		base += 1000000000000
	}
	markers := make(map[string]string)
	var edits []edit
	toks := sqlfile.LexCode(text)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		var marker string
		end := t.End
		if _, n := sqlfile.PlaceholderAt(toks, i); n > 0 {
			marker = strconv.Itoa(base + len(markers))
			end = toks[i+n-1].End
			i += n - 1
		} else if t.IsQuoted() && len(envsub.Scan(t.Text)) > 0 {
			marker = sqlfile.QuoteString(prefix + strconv.Itoa(len(markers)))
		} else {
			continue
		}
		markers[marker] = text[t.Off:end]
		edits = append(edits, edit{t.Off, end, marker})
	}

	return apply(text, edits), markers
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
