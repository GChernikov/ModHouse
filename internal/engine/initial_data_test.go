package engine

import (
	"os"
	"strings"
	"testing"
)

func TestInitialDataArtifact(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	d := &Dump{Lock: &SchemaLock{}, live: true, InitialData: []DumpFile{
		{Path: "journal.sql", Content: []byte(initialDataEmpty)},
	}}
	if err := d.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	if got, err := root.ReadFile("initial_data/journal.sql"); err != nil || string(got) != initialDataEmpty {
		t.Fatalf("artifact: %q %v", got, err)
	}
	d.InitialData = nil
	if err := d.Write(root, "schema"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("initial_data/journal.sql"); !os.IsNotExist(err) {
		t.Fatalf("stale artifact: %v", err)
	}
}

func TestInitialDataSQL(t *testing.T) {
	valid := "INSERT INTO `journal` (`a`)" + initialDataValues + "('literal ${NAME};');\n"
	for _, tc := range []struct {
		sql string
		ok  bool
	}{
		{initialDataEmpty, true},
		{valid, true},
		{strings.Replace(valid, "journal", "other", 1), false},
		{valid + "DROP TABLE journal;\n", false},
		{"", false},
	} {
		if err := validateDataSQL("journal", tc.sql); (err == nil) != tc.ok {
			t.Errorf("validation %q: %v", tc.sql, err)
		}
	}
}

func TestInitialDataRowLimit(t *testing.T) {
	header := "INSERT INTO `journal` (`a`)" + initialDataValues
	// Many nested tuples or parentheses inside strings are still one row each.
	maxRows := header + strings.Repeat("((1,'(')),", initialDataRows-1) + "((1,')'));\n"
	if err := validateDataSQL("journal", maxRows); err != nil {
		t.Fatal(err)
	}
	tooMany := header + strings.Repeat("(1),", initialDataRows) + "(1);\n"
	if err := validateDataSQL("journal", tooMany); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized artifact: %v", err)
	}
}
