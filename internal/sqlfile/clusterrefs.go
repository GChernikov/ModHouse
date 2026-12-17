package sqlfile

import (
	"slices"
	"strings"
)

// ClusterRef is the table a call of cluster() or clusterAllReplicas() names, each part
// without its quotes: cluster('c', 'db.t'), cluster('c', db.t), cluster('c', 'db', 't').
type ClusterRef struct {
	Cluster, Database, Table string

	cluster, database [2]int // the bytes of each
	literal           bool   // the database is in a string literal
	rest              string // what follows it there: ".t"
}

// ClusterRefs returns the tables src, a statement, reads through a cluster, after FROM,
// JOIN or a comma of FROM, in the order of the text. A call whose cluster or table is an expression names
// none, and the SQL of a dictionary query is not looked into.
func ClusterRefs(src string) []ClusterRef { return clusterRefs(LexCode(src)) }

func clusterRefs(toks []Token) []ClusterRef {
	var out []ClusterRef
	for i := range toks {
		if !RemoteCall(toks, i) || !strings.HasPrefix(toks[i].Text, "cluster") || !tableOfFrom(toks, i) {
			continue
		}
		if r, ok := clusterRef(toks, arguments(toks, i+1)); ok && r.Cluster != "" && r.Database != "" {
			out = append(out, r)
		}
	}

	return out
}

// tableOfFrom reports whether a table of FROM or JOIN starts at toks[i].
func tableOfFrom(toks []Token, i int) bool {
	if i == 0 {
		return false
	}
	prev := toks[i-1]
	if prev.Is(",") {
		prev = ListOf(toks, i-1)
	}

	return prev.Is("FROM") || prev.Is("JOIN")
}

// RemoteCall reports whether toks[i] is the name of a call of a table function that reads
// other servers: its names are theirs, also one equal to a name of this one.
func RemoteCall(toks []Token, i int) bool {
	if toks[i].Kind != Word || i+1 >= len(toks) || !toks[i+1].Is("(") {
		return false
	}
	switch toks[i].Text {
	case "remote", "remoteSecure", "cluster", "clusterAllReplicas":
	default:
		return false
	}
	// TABLE cluster (…), INDEX cluster (…): an object or a part of one of that name
	before := []string{"TABLE", "VIEW", "DICTIONARY", "EXISTS", "TO", ".", "INDEX", "PROJECTION", "CONSTRAINT"}

	return i == 0 || !slices.ContainsFunc(before, toks[i-1].Is)
}

// clusterRef reads the arguments args.
func clusterRef(toks []Token, args [][2]int) (ClusterRef, bool) {
	var r ClusterRef
	if len(args) < 2 {
		return r, false
	}
	var ok bool
	if r.Cluster, ok = nameOf(toks, args[0]); !ok {
		return r, false
	}
	span := func(from, to int) [2]int { return [2]int{toks[from].Off, toks[to-1].End} }
	r.cluster = span(args[0][0], args[0][1])
	from, to := args[1][0], args[1][1]
	// db.t, also ${X}.t: the names around the last dot.
	if to-from > 2 && toks[to-2].Is(".") && toks[to-1].IsName() {
		r.Database, ok = nameOf(toks, [2]int{from, to - 2})
		r.Table, r.database = toks[to-1].Value, span(from, to-2)

		return r, ok
	}
	if r.Database, ok = nameOf(toks, args[1]); !ok {
		return r, false
	}
	r.database, r.literal = span(from, to), toks[from].Kind == String
	if dot := firstDot(r.Database); r.literal && dot >= 0 {
		r.Database, r.Table, r.rest = r.Database[:dot], r.Database[dot+1:], r.Database[dot:]

		return r, true
	}
	if len(args) < 3 {
		return r, false
	}
	r.Table, ok = nameOf(toks, args[2])

	return r, ok
}

// firstDot is the index of the first dot of v outside its placeholders, -1 without one.
func firstDot(v string) int {
	in := false
	for i := range len(v) {
		switch {
		case strings.HasPrefix(v[i:], "${"):
			in = true
		case v[i] == '}':
			in = false
		case v[i] == '.' && !in:
			return i
		}
	}

	return -1
}

// nameOf is the name the tokens at are: an identifier, a string literal or a placeholder.
func nameOf(toks []Token, at [2]int) (string, bool) {
	from, to := at[0], at[1]
	if from >= to {
		return "", false
	}
	if name, n := PlaceholderAt(toks, from); n > 0 && n == to-from {
		return "${" + name + "}", true
	}
	switch t := toks[from]; {
	case to-from != 1:
		return "", false
	case t.IsQuoted():
		return Unquote(t.Text), true
	default:
		return t.Value, t.IsName()
	}
}

// InClusterRef reports whether the byte at off is in the cluster or the database of a
// ClusterRef of st.
func InClusterRef(st Statement, off int) bool {
	for _, r := range clusterRefs(st.Tokens) {
		if off >= r.cluster[0] && off < r.cluster[1] || off >= r.database[0] && off < r.database[1] {
			return true
		}
	}

	return false
}

// BindClusterRefs returns src with the cluster and the database of each of its ClusterRefs
// replaced by those of refs. It reports false where src has not as many.
func BindClusterRefs(src string, refs []ClusterRef) (string, bool) {
	all := ClusterRefs(src)
	if len(all) != len(refs) {
		return "", false
	}
	var b strings.Builder
	at := 0
	write := func(where [2]int, text string) {
		b.WriteString(src[at:where[0]] + text)
		at = where[1]
	}
	for n, r := range all {
		to := refs[n]
		if to.Cluster != r.Cluster {
			write(r.cluster, QuoteString(to.Cluster))
		}
		switch {
		case to.Database == r.Database:
		case r.literal:
			write(r.database, QuoteString(to.Database+r.rest))
		default:
			write(r.database, QuoteName(to.Database))
		}
	}

	return b.String() + src[at:], true
}
