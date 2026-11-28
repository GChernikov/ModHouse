package modtest

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/project"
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
		"m/tests/contracts/a.csv":                    "name,type\nid,UInt64\nt,\"Tuple(a UInt8, b String)\"\n",
		"m/tests/contracts/b.csv":                    "name,type\n",
		"m/tests/contracts/b.sql":                    "-- a parameterised view\nSELECT * FROM b(x = 1); -- the end\n",
		"m/tests/contracts/notes.txt":                "ignored",
		"m/tests/contracts/nested/x.csv":             "not loaded",
		"m/tests/scenarios/z/given/02_orders.jsonl":  "{}\n",
		"m/tests/scenarios/z/given/01_customers.csv": "id\n1\n",
		"m/tests/scenarios/z/given/03_reload.sql":    "SYSTEM RELOAD DICTIONARY d",
		"m/tests/scenarios/z/given/notes.txt":        "ignored",
		"m/tests/scenarios/z/expect/rows.sql":        "SELECT 1 -- one\n, 2;\n-- the end",
		"m/tests/scenarios/z/expect/rows.csv":        "\"1\"\n1\n",
		"m/tests/scenarios/z/expect/missing.sql":     "SELECT * FROM t",
		"m/tests/scenarios/z/expect/missing.error":   "UNKNOWN_TABLE\n",
		"m/tests/scenarios/z/expect/new.sql":         "SELECT 2",
		"m/tests/scenarios/z/teardown.sql":           "SELECT 1",
		"m/tests/scenarios/a/expect/q.sql":           "SELECT 1",
		"m/tests/README.md":                          "ignored",
	})
	got, err := loadTests(fsys, "m", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.contracts) != 2 || got.contracts[0].Object != "a" || len(got.contracts[0].Columns) != 2 ||
		got.contracts[0].Columns[1].Type != "Tuple(a UInt8, b String)" || got.contracts[1].Object != "b" ||
		len(got.contracts[1].Columns) != 0 || got.contracts[1].Query != "SELECT * FROM b(x = 1)" {
		t.Fatalf("contracts %+v", got.contracts)
	}
	if len(got.scenarios) != 2 || got.scenarios[0].Name != "a" || got.scenarios[0].Teardown != "" {
		t.Fatalf("scenarios %+v", got.scenarios)
	}
	z := got.scenarios[1]
	given := "m/tests/scenarios/z/given/01_customers.csv m/tests/scenarios/z/given/02_orders.jsonl " +
		"m/tests/scenarios/z/given/03_reload.sql"
	if strings.Join(z.Given, " ") != given || z.Teardown != "m/tests/scenarios/z/teardown.sql" {
		t.Fatalf("scenario z %+v", z)
	}
	if len(z.Expect) != 3 || z.Expect[0].Name != "missing" || z.Expect[0].Error != "UNKNOWN_TABLE" ||
		z.Expect[1].Name != "new" || z.Expect[1].HasCSV || z.Expect[2].CSV != "\"1\"\n1\n" ||
		z.Expect[2].Path != "m/tests/scenarios/z/expect/rows.sql" || z.Expect[2].Query != "SELECT 1 -- one\n, 2" {
		t.Fatalf("expect %+v", z.Expect)
	}
	if none, err := loadTests(fsys, "other", nil); err != nil || len(none.contracts)+len(none.scenarios) != 0 {
		t.Fatalf("module without tests/: %+v, %v", none, err)
	}
	if g := givenTable("m/tests/scenarios/z/given/01_raw_orders.csv"); g != "raw_orders" {
		t.Errorf("table %q", g)
	}

	for name, files := range map[string]map[string]string{
		"contract without header": {"m/tests/contracts/a.csv": "id,UInt64\n"},
		"contract empty":          {"m/tests/contracts/a.csv": ""},
		"contract of 3 fields":    {"m/tests/contracts/a.csv": "name,type\nid,UInt64,x\n"},
		"contract query empty":    {"m/tests/contracts/a.csv": "name,type\n", "m/tests/contracts/a.sql": "-- only a comment\n"},
		"contract of 2 queries":   {"m/tests/contracts/a.csv": "name,type\n", "m/tests/contracts/a.sql": "SELECT 1; SELECT 2"},
		"expect of 2 queries":     {"m/tests/scenarios/s/expect/q.sql": "SELECT 1;\nSELECT 2;\n"},
		"expect empty":            {"m/tests/scenarios/s/expect/q.sql": ""},
		"csv and error": {
			"m/tests/scenarios/s/expect/q.sql": "SELECT 1", "m/tests/scenarios/s/expect/q.csv": "x",
			"m/tests/scenarios/s/expect/q.error": "X",
		},
	} {
		if _, err := loadTests(mapFS(files), "m", nil); !errors.Is(err, ErrInvalidTest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCompareText(t *testing.T) {
	for _, tc := range []struct{ want, got, failure string }{
		{"\"x\"\n2\n", "\"x\"\n1\n", "f.csv; - expected, + actual:\n  \"x\"\n- 2\n+ 1"},
		{"\"x\"\r\n1\r\n", "\"x\"\n1\n", "differs only by CRLF"},
		{"\ufeff\"x\"\n1\n", "\"x\"\n1\n", "differs only by CRLF line ends, a byte order mark"},
		{"\"x\"\n1", "\"x\"\n1\n", "the line end after the last row"},
	} {
		err := compareText("f.csv", tc.want, tc.got)
		if err == nil || !strings.Contains(err.Error(), tc.failure) {
			t.Errorf("%q vs %q: %v", tc.want, tc.got, err)
		}
	}
}

// TestLoadConsumers: the queries of a consumer with their optional columns and
// parameters; a folder that cannot be read is one case with the problem.
func TestLoadConsumers(t *testing.T) {
	fsys := mapFS(map[string]string{
		"c/billing/a.sql":    "-- the query\nSELECT {x:UInt8} AS x;\n",
		"c/billing/a.csv":    "name,type\nx,UInt8\n",
		"c/billing/a.params": "name,value\nx,7\n",
		"c/billing/b.sql":    "SELECT 1",
		"c/billing/b.txt":    "ignored: rule test_layout",
	})
	got, err := loadConsumer(fsys, project.Consumer{Name: "billing", Dir: "c/billing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Case != "contract/billing/a" || got[0].Query != "SELECT {x:UInt8} AS x" ||
		!got[0].HasColumns || len(got[0].Columns) != 1 || got[0].Params["x"] != "7" ||
		got[1].Case != "contract/billing/b" || got[1].HasColumns || got[1].Params != nil {
		t.Fatalf("consumer %+v", got)
	}
	got, err = loadConsumer(fsys, project.Consumer{Name: "gone", Dir: "c/gone", Problem: "a symlink to nothing"})
	if err != nil || len(got) != 1 || got[0].Case != "contract/gone" || got[0].Problem != "a symlink to nothing" {
		t.Fatalf("problem %+v, %v", got, err)
	}
	for name, files := range map[string]map[string]string{
		"params without header": {"c/billing/a.sql": "SELECT 1", "c/billing/a.params": "x,1\n"},
		"columns of 3 fields":   {"c/billing/a.sql": "SELECT 1", "c/billing/a.csv": "name,type\nx,UInt8,y\n"},
		"two queries":           {"c/billing/a.sql": "SELECT 1; SELECT 2"},
	} {
		if _, err := loadConsumer(mapFS(files), project.Consumer{Name: "billing", Dir: "c/billing"}); !errors.Is(err,
			ErrInvalidTest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
