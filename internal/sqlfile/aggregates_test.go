package sqlfile

import "testing"

func TestAggregates(t *testing.T) {
	is := AggregateFunctions(map[string]bool{
		"sum": true, "count": true, "quantile": true, "uniq": true, "max": true,
		"argMax": true, "any": true,
	}, []string{"If", "State", "Merge", "OrNull"})
	const (
		no    = NoAggregation
		yes   = Aggregated
		picks = PicksRows
	)
	for q, want := range map[string]Aggregation{
		"SELECT k, sum(v) AS s FROM src GROUP BY k":                                      yes,
		"SELECT count() FROM src":                                                        yes,
		"SELECT COUNT() FROM src":                                                        yes,
		"SELECT k, uniqStateIf(v, v > 0) FROM src GROUP BY k":                            yes,
		"SELECT quantile(0.5)(v) FROM src":                                               yes,
		"SELECT quantile(0.5)(v) OVER (PARTITION BY k) FROM src":                         no,
		"SELECT k, v FROM src":                                                           no,
		"SELECT k, sum(v) OVER (PARTITION BY k) FROM src":                                no,
		"SELECT k FROM src WHERE k IN (SELECT k FROM t GROUP BY k)":                      no,
		"WITH a AS (SELECT k, count() AS c FROM t GROUP BY k) SELECT k, c FROM a":        no,
		"SELECT s.k FROM src AS s LEFT JOIN (SELECT k, max(v) FROM tgt GROUP BY k) AS m": no,
		"SELECT k FROM a UNION ALL SELECT k FROM b GROUP BY k":                           picks,
		"SELECT `sum` FROM src":                                                          no,
		"SELECT 'count(' FROM src":                                                       no,
		"SELECT k, argMax(v, t) AS v, max(t) AS t FROM src GROUP BY k":                   picks,
		"SELECT k, any(v), sum(n) FROM src GROUP BY k":                                   yes,
		"SELECT k, v FROM src GROUP BY k, v":                                             picks,
		"SELECT MAX(t) FROM src":                                                         picks,
		"SELECT k, maxIf(t, t > 0) FROM src GROUP BY k":                                  yes,
	} {
		if got := Aggregates(q, is); got != want {
			t.Errorf("%s: %d, want %d", q, got, want)
		}
	}
}
