package ddl

import (
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// diffContext is the number of unchanged lines shown around a change.
const diffContext = 2

// LineDiff returns the lines of a and b as a diff: "- " only in a, "+ " only in b,
// "  " in both; unchanged lines further than diffContext from a change are folded into
// "  …". Equal input gives "".
func LineDiff(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")

	return render(script(x, y, align(len(x), len(y), func(i, j int) bool { return x[i] == y[j] })))
}

type line struct {
	op   byte
	text string
}

// script returns the lines of x and y in order by the matches of align, deletions
// first.
func script(x, y []string, match []int) []line {
	lines := make([]line, 0, len(x)+len(y))
	j := 0
	for i, to := range match {
		if to < 0 {
			lines = append(lines, line{'-', x[i]})

			continue
		}
		for ; j < to; j++ {
			lines = append(lines, line{'+', y[j]})
		}
		lines = append(lines, line{' ', x[i]})
		j++
	}
	for ; j < len(y); j++ {
		lines = append(lines, line{'+', y[j]})
	}

	return lines
}

// render prints the changed lines with diffContext lines around them.
func render(lines []line) string {
	near := make([]bool, len(lines))
	changed := false
	for k, l := range lines {
		if l.op == ' ' {
			continue
		}
		changed = true
		for d := max(0, k-diffContext); d <= min(len(lines)-1, k+diffContext); d++ {
			near[d] = true
		}
	}
	if !changed {
		return ""
	}
	var out strings.Builder
	folded := false
	for k, l := range lines {
		if !near[k] {
			if !folded {
				out.WriteString("  …\n")
			}
			folded = true

			continue
		}
		folded = false
		out.WriteByte(l.op)
		out.WriteByte(' ')
		out.WriteString(l.text)
		out.WriteByte('\n')
	}

	return strings.TrimSuffix(out.String(), "\n")
}

// NullableFact explains a difference of Nullable only (docs/research/SERVER_FACTS.md,
// A5).
const NullableFact = "the columns differ in Nullable only: with data_type_default_nullable in the profile, " +
	"CREATE makes a column without NULL / NOT NULL Nullable and ALTER ADD / MODIFY COLUMN does not before " +
	"ClickHouse 26.10 (before 26.6 NOT NULL under ON CLUSTER also became Nullable) — a fact of the server, not " +
	"of the migration: write Nullable(…) or the plain type with NOT NULL in both"

// NullableOnly reports whether two DDLs differ, and are equal once every Nullable(T)
// is T and NULL / NOT NULL after a type are dropped.
func NullableOnly(a, b string) bool {
	return a != b && slices.Equal(withoutNullable(a), withoutNullable(b))
}

func withoutNullable(ddl string) []string {
	var (
		out    []string
		closes []int // depths of the parentheses of Nullable(
		depth  int
	)
	toks := sqlfile.Lex(ddl)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.Kind == sqlfile.Comment:
		case t.Is("Nullable") && i+1 < len(toks) && toks[i+1].Is("("):
			depth++
			closes = append(closes, depth)
			i++
		case t.Is("("):
			depth++
			out = append(out, t.Text)
		case t.Is(")") && len(closes) > 0 && closes[len(closes)-1] == depth:
			closes = closes[:len(closes)-1]
			depth--
		case t.Is(")"):
			depth--
			out = append(out, t.Text)
		case strings.EqualFold(t.Text, "NOT") && i+1 < len(toks) && strings.EqualFold(toks[i+1].Text, "NULL"):
			i++
		case strings.EqualFold(t.Text, "NULL") && t.Kind == sqlfile.Word:
		default:
			out = append(out, t.Text)
		}
	}

	return out
}

// align returns for every element of a sequence of n the index of the element of a
// sequence of m it is matched with in a longest common subsequence (-1: none); eq
// tells the elements that match. Myers' algorithm: O((n+m)·d) for d differences, the
// few tokens SHOW CREATE adds or drops.
func align(n, m int, eq func(i, j int) bool) []int {
	// trace[d] is v before step d, for the diagonals -d-1 … d+1; v[k] is the furthest
	// x on diagonal k = x-y.
	var trace [][]int
	v := map[int]int{}
	for d := 0; d <= n+m; d++ {
		w := make([]int, 2*d+3)
		for k := -d - 1; k <= d+1; k++ {
			w[k+d+1] = v[k]
		}
		trace = append(trace, w)
		for k := -d; k <= d; k += 2 {
			x := v[k-1] + 1
			if k == -d || (k != d && v[k-1] < v[k+1]) {
				x = v[k+1]
			}
			y := x - k
			for x < n && y < m && eq(x, y) {
				x, y = x+1, y+1
			}
			v[k] = x
			if x >= n && y >= m {
				return backtrack(trace, n, m)
			}
		}
	}

	return nil // not reached: d = n+m reaches the end
}

// backtrack returns the matches of the path that align found, from its end.
func backtrack(trace [][]int, n, m int) []int {
	match := make([]int, n)
	for i := range match {
		match[i] = -1
	}
	at := func(d, k int) int { return trace[d][k+d+1] }
	x, y := n, m
	for d := len(trace) - 1; d > 0; d-- {
		k := x - y
		prev := k - 1
		if k == -d || (k != d && at(d, k-1) < at(d, k+1)) {
			prev = k + 1
		}
		px := at(d, prev)
		py := px - prev
		for x > px && y > py {
			x, y = x-1, y-1
			match[x] = y
		}
		x, y = px, py
	}
	for x > 0 && y > 0 {
		x, y = x-1, y-1
		match[x] = y
	}

	return match
}
