package sqlfile

import "testing"

func TestClusterRefs(t *testing.T) {
	type ref struct{ cluster, database, table string }
	for q, want := range map[string]ref{
		"SELECT 1 FROM cluster('c', 'x.t')":                          {"c", "x", "t"},
		"SELECT 1 FROM cluster(c, x.t)":                              {"c", "x", "t"},
		"SELECT 1 FROM clusterAllReplicas('{c}', `x-y`.`t`)":         {"{c}", "x-y", "t"},
		"SELECT 1 FROM cluster('c', 'x', 't')":                       {"c", "x", "t"},
		"SELECT 1 FROM cluster('c', x, t)":                           {"c", "x", "t"},
		"SELECT 1 FROM cluster('c', 'x.t', cityHash64(a, b))":        {"c", "x", "t"},
		"SELECT 1 FROM cluster('${C}', '${m.cluster.c.x}.t')":        {"${C}", "${m.cluster.c.x}", "t"},
		"SELECT 1 FROM cluster('${C}', '${E}_x.t')":                  {"${C}", "${E}_x", "t"},
		"SELECT 1 FROM cluster('c', '${A}.t_${E.x}')":                {"c", "${A}", "t_${E.x}"},
		"CREATE TABLE x.cluster (a, b.c)":                            {},
		"CREATE TABLE t (a UInt8, INDEX cluster (a, b, c))":          {},
		"SELECT 1 FROM cluster('c', '', 't')":                        {},
		"SELECT 1 FROM cluster('c', '.t')":                           {},
		"SELECT 1 FROM cluster('c', `x.t`)":                          {},
		"SELECT a, cluster('c', 'x.t') FROM t":                       {},
		"SELECT 1 FROM t AS a, cluster('c', 'x.t') AS b":             {"c", "x", "t"},
		"SELECT 1 FROM cluster('c', `${CH_DB}`.t)":                   {"c", "${CH_DB}", "t"},
		"SELECT 1 FROM cluster('c', ${m.x}.t)":                       {"c", "${m.x}", "t"},
		"SELECT 1 FROM cluster('c', '${m.x}', 't')":                  {"c", "${m.x}", "t"},
		"SELECT 1 FROM cluster('c', numbers(10))":                    {},
		"SELECT 1 FROM cluster('c', view(SELECT 1 FROM x.t))":        {},
		"SELECT 1 FROM cluster('c', 't')":                            {},
		"SELECT 1 FROM cluster(concat('a', 'b'), 'x.t')":             {},
		"SELECT cluster, 'x.t' FROM cluster.x AS clusterAllReplicas": {},
	} {
		refs := ClusterRefs(q)
		if want == (ref{}) {
			if len(refs) != 0 {
				t.Errorf("%s: %+v", q, refs)
			}

			continue
		}
		if len(refs) != 1 || (ref{refs[0].Cluster, refs[0].Database, refs[0].Table}) != want {
			t.Errorf("%s: %+v", q, refs)
		}
	}
}

func TestBindClusterRefs(t *testing.T) {
	const q = "SELECT 1 FROM cluster('c', 'x.t') AS a, cluster(c, x.t) AS b JOIN cluster('c', 'x', 't') AS d, cluster('c', 'x.k')"
	refs := ClusterRefs(q)
	for i := range refs[:3] {
		refs[i].Cluster, refs[i].Database = "${C}", "${m.x}"
	}
	want := "SELECT 1 FROM cluster('${C}', '${m.x}.t') AS a, cluster('${C}', `${m.x}`.t) AS b " +
		"JOIN cluster('${C}', '${m.x}', 't') AS d, cluster('c', 'x.k')"
	if got, ok := BindClusterRefs(q, refs); !ok || got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
