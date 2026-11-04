package modhousetest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

func mapFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for p, c := range files {
		fsys[p] = &fstest.MapFile{Data: []byte(c)}
	}

	return fsys
}

func TestLoadTests(t *testing.T) {
	fsys := mapFS(map[string]string{
		"m/tests/contracts/a.yaml":         "table: a\nchecks: [compile]\n",
		"m/tests/contracts/b.yml":          "table: b\n",
		"m/tests/contracts/notes.txt":      "ignored",
		"m/tests/contracts/nested/x.yaml":  "not: loaded",
		"m/tests/scenarios/z/scenario.yml": "checks: [{name: c, query: SELECT 1}]\n",
		"m/tests/scenarios/a/scenario.yaml": "name: first\nfixtures: [{table: t, file: f.jsonl}]\n" +
			"checks: [{name: c, query_file: q.sql, expected_rows_file: r.json}]\n",
		"m/tests/README.md": "ignored",
	})
	got, err := loadTests(fsys, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.contracts) != 2 || got.contracts[0].Table != "a" || got.contracts[1].Table != "b" {
		t.Fatalf("contracts %+v", got.contracts)
	}
	if len(got.scenarios) != 2 || got.scenarios[0].Name != "first" || got.scenarios[0].dir != "m/tests/scenarios/a" ||
		got.scenarios[1].Name != "scenario.yml" {
		t.Fatalf("scenarios %+v", got.scenarios)
	}
	if none, err := loadTests(fsys, "other"); err != nil || len(none.contracts)+len(none.scenarios) != 0 {
		t.Fatalf("module without tests/: %+v, %v", none, err)
	}

	for name, files := range map[string]map[string]string{
		"contract without table": {"m/tests/contracts/a.yaml": "checks: [compile]\n"},
		"check without name":     {"m/tests/s.yaml": "checks: [{query: SELECT 1}]\n"},
		"check without query":    {"m/tests/s.yaml": "checks: [{name: c}]\n"},
		"json and rows": {"m/tests/s.yaml": "checks: [{name: c, query: SELECT 1, expected_json_file: a.json, " +
			"expected_rows: [[\"1\"]]}]\n"},
		"fixture without file": {"m/tests/s.yaml": "fixtures: [{name: f, table: t}]\n"},
		"bad yaml":             {"m/tests/s.yaml": "checks: {\n"},
	} {
		if _, err := loadTests(mapFS(files), "m"); !errors.Is(err, ErrInvalidTest) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := readRelative(fsys, "m", "f.csv", ".jsonl"); !errors.Is(err, ErrInvalidTest) {
		t.Errorf("fixture extension: %v", err)
	}
}

func TestCompare(t *testing.T) {
	var want []map[string]any
	if err := decodeJSON([]byte(`[{"id": 1, "v": "x"}]`), &want); err != nil {
		t.Fatal(err)
	}
	for row, ok := range map[string]bool{
		`[{"id": 1, "v": "x", "extra": 2}]`: true,
		`[{"id": 1.0, "v": "x"}]`:           false, // numbers compare by textual form
		`[{"id": "1", "v": "x"}]`:           false, // number vs string
		`[{"id": 1}]`:                       false, // field missing
		`[]`:                                false,
	} {
		var got []map[string]any
		if err := decodeJSON([]byte(row), &got); err != nil {
			t.Fatal(err)
		}
		if err := compareJSONRows(got, want); (err == nil) != ok {
			t.Errorf("%s: %v", row, err)
		}
	}

	var rows [][]string
	if err := json.Unmarshal([]byte(`[["1", "a"]]`), &rows); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		got  [][]string
		want string
	}{
		{[][]string{{"1", "a"}}, ""},
		{[][]string{{"1"}}, "width mismatch"},
		{[][]string{{"1", "b"}}, `column 1 mismatch: got="b" expected="a"`},
		{nil, "row count mismatch"},
	} {
		err := compareStringRows(tc.got, rows)
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%v: %v, want %q", tc.got, err, tc.want)
		}
	}
}

func TestSameFiles(t *testing.T) {
	a := mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "2"})
	for name, tc := range map[string]struct {
		b    fstest.MapFS
		same bool
	}{
		"same":    {mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "2"}), true},
		"edited":  {mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "3"}), false},
		"added":   {mapFS(map[string]string{"m/x.sql": "1", "m/y.sql": "2", "m/z.sql": ""}), false},
		"removed": {mapFS(map[string]string{"m/x.sql": "1"}), false},
	} {
		if got, err := sameFiles(a, tc.b); err != nil || got != tc.same {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
