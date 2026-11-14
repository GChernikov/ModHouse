package runner

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

func TestStatements(t *testing.T) {
	src := "-- +goose NO TRANSACTION\n-- lead\nSELECT 1 // x; y\n, 2; SELECT 'a;\nb'; # c;\n" +
		"-- +goose StatementBegin\nSELECT 'in; block'\n-- +goose StatementEnd\n" +
		"-- +goose Down\nSELECT 3 /* d;\n */\n"
	want := []statement{{"SELECT 1 // x; y\n, 2", 3}, {"SELECT 'a;\nb'", 4}, {"SELECT 'in; block'", 7}}
	if got := statements(src, sqlfile.Up); !reflect.DeepEqual(got, want) {
		t.Errorf("up:\n%+v\nwant\n%+v", got, want)
	}
	if got := statements(src, sqlfile.Down); !reflect.DeepEqual(got, []statement{{"SELECT 3", 10}}) {
		t.Errorf("down: %+v", got)
	}
	// Down only: Up has no statement.
	if got := statements("-- +goose Up\n-- nothing\n-- +goose Down\nSELECT 1;\n", sqlfile.Up); got != nil {
		t.Errorf("empty up: %+v", got)
	}
}

func TestSourceText(t *testing.T) {
	source := "CREATE TABLE t (p String DEFAULT '${P}') ENGINE = Memory;\nSELECT '${Q}'"
	sql := "CREATE TABLE t (p String DEFAULT 's3cr3t') ENGINE = Memory;\nSELECT 'a'"
	shown := statements(source, sqlfile.Up)
	n := len(statements(sql, sqlfile.Up))
	if got := sourceText(shown, n, 0); got != "CREATE TABLE t (p String DEFAULT '${P}') ENGINE = Memory" {
		t.Errorf("got %s", got)
	}
	// A value with a ; outside a literal splits the substituted SQL differently.
	if got := sourceText(shown, n+1, 1); !strings.HasPrefix(got, "<not shown") {
		t.Errorf("split differs: %s", got)
	}
}
