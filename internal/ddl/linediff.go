package ddl

import "strings"

// diffContext is the number of unchanged lines shown around a change.
const diffContext = 2

// LineDiff returns the lines of a and b as a diff: "- " only in a, "+ " only in b,
// "  " in both; unchanged lines further than diffContext from a change are folded into
// "  …". Equal input gives "".
func LineDiff(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	// lcs[i][j]: length of the longest common subsequence of x[i:] and y[j:].
	lcs := make([][]int, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}

	return render(script(x, y, lcs))
}

type line struct {
	op   byte
	text string
}

// script walks the LCS table: the lines of x and y in order, deletions first.
func script(x, y []string, lcs [][]int) []line {
	var lines []line
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			lines = append(lines, line{' ', x[i]})
			i++
			j++
		case i < len(x) && (j == len(y) || lcs[i+1][j] >= lcs[i][j+1]):
			lines = append(lines, line{'-', x[i]})
			i++
		default:
			lines = append(lines, line{'+', y[j]})
			j++
		}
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
