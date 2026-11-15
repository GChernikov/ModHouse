package sqlfile

import "testing"

func TestAggregates(t *testing.T) {
	is := AggregateFunctions(map[string]bool{"sum": true, "count": true, "quantile": true, "uniq": true, "max": true},
		[]string{"If", "State", "Merge", "OrNull"})
	for q, want := range map[string]bool{
		"SELECT k, sum(v) AS s FROM src GROUP BY k":                                      true,
		"SELECT count() FROM src":                                                        true,
		"SELECT COUNT() FROM src":                                                        true,
		"SELECT k, uniqStateIf(v, v > 0) FROM src GROUP BY k":                            true,
		"SELECT quantile(0.5)(v) FROM src":                                               true,
		"SELECT k, v FROM src":                                                           false,
		"SELECT k, sum(v) OVER (PARTITION BY k) FROM src":                                false,
		"SELECT k FROM src WHERE k IN (SELECT k FROM t GROUP BY k)":                      false,
		"WITH a AS (SELECT k, count() AS c FROM t GROUP BY k) SELECT k, c FROM a":        false,
		"SELECT s.k FROM src AS s LEFT JOIN (SELECT k, max(v) FROM tgt GROUP BY k) AS m": false,
		"SELECT k FROM a UNION ALL SELECT k FROM b GROUP BY k":                           true,
		"SELECT `sum` FROM src":                                                          false,
		"SELECT 'count(' FROM src":                                                       false,
	} {
		if got := Aggregates(q, is); got != want {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
}
