package sqlfile

import (
	"slices"
	"strings"
)

// Aggregation is how the outer query of a SELECT aggregates (Aggregates).
type Aggregation int

const (
	// NoAggregation: one row per input row.
	NoAggregation Aggregation = iota
	// Aggregated: a GROUP BY or an aggregate function.
	Aggregated
	// PicksRows: aggregated, every aggregate function of the outer query, if any, picks
	// the value of a row (argMax, max, any, anyLast): the rows deduplicated or the latest
	// state per key, which a ReplacingMergeTree keeps across insert blocks.
	PicksRows
)

// picking are the aggregate functions that pick the value of a row (PicksRows).
var picking = []string{"argMax", "max", "any", "anyLast"}

// Aggregates reports how the outer query of a SELECT (any branch of a UNION) aggregates:
// a GROUP BY outside parentheses, or a call outside parentheses of a function
// isAggregate accepts, not followed by OVER (a window). Subqueries and CTEs are inside
// parentheses, so their aggregation does not count. query is the query as the server
// prints it (system.tables.as_select); isAggregate gets the name as written, combinators
// included.
func Aggregates(query string, isAggregate func(name string) bool) Aggregation {
	toks := LexCode(query)
	depth := 0
	aggregated, other := false, false
	for i, t := range toks {
		switch {
		case t.Is("("):
			depth++
		case t.Is(")"):
			depth--
		case depth != 0 || t.Kind != Word:
		case t.Is("GROUP") && i+1 < len(toks) && toks[i+1].Is("BY"):
			aggregated = true
		case i+1 < len(toks) && toks[i+1].Is("(") && isAggregate(t.Text) && !window(toks, i+1):
			aggregated = true
			other = other || !slices.ContainsFunc(picking, func(f string) bool { return strings.EqualFold(f, t.Text) })
		}
	}
	switch {
	case other:
		return Aggregated
	case aggregated:
		return PicksRows
	}

	return NoAggregation
}

// window reports whether the call whose arguments open at toks[open] is followed by
// OVER (a window function: one row per input row).
func window(toks []Token, open int) bool {
	depth := 0
	for i := open; i < len(toks); i++ {
		switch {
		case toks[i].Is("("):
			depth++
		case toks[i].Is(")"):
			depth--
			if depth == 0 {
				// a parametric aggregate: quantile(0.5)(x)
				if i+1 < len(toks) && toks[i+1].Is("(") {
					continue
				}

				return i+1 < len(toks) && toks[i+1].Is("OVER")
			}
		}
	}

	return false
}

// AggregateFunctions returns isAggregate for Aggregates: functions are the aggregate
// functions of the server (system.functions, is_aggregate; case-insensitive ones
// lower-cased), combinators its combinators (system.aggregate_function_combinators),
// which may follow a name any number of times (sumIf, uniqStateIf, countArrayOrNull).
func AggregateFunctions(functions map[string]bool, combinators []string) func(string) bool {
	var is func(string, int) bool
	is = func(name string, depth int) bool {
		if functions[name] || functions[strings.ToLower(name)] {
			return true
		}
		if depth > 4 {
			return false
		}
		for _, c := range combinators {
			if base, ok := strings.CutSuffix(name, c); ok && base != "" && is(base, depth+1) {
				return true
			}
		}

		return false
	}

	return func(name string) bool { return is(name, 0) }
}
