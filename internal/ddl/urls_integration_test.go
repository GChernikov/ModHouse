//go:build integration

package ddl_test

import (
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// TestFormatURLs: the formatter never sees a URL (the markers of hideURLs), yet a URL
// without a password comes back exactly as the server formats it, its escapes included;
// a URL with a password comes back with the password [HIDDEN]. Two URLs that differ only
// in their query are different also where Same asks EXPLAIN AST (parentheses differ).
func TestFormatURLs(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	conn := chtest.Open(t, env)
	ctx := t.Context()
	table := func(url string) string {
		return "CREATE TABLE u (id UInt64) ENGINE = URL(" + url + ", CSV)"
	}
	for _, url := range []string{
		`'http://h/x'`,
		`'https://h:8443/x?a=it''s&b=c\'d'`,
		`'http://h/p\\q?t=${X}&u=%20'`,
		`'http://u@h/é?q=ü\tv'`,
	} {
		var plain string
		if err := conn.QueryRowContext(ctx, "SELECT formatQuery(?)", table(url)).Scan(&plain); err != nil {
			t.Fatal(err)
		}
		got, err := ddl.Format(ctx, conn, table(url))
		if err != nil {
			t.Fatal(err)
		}
		if got != plain {
			t.Errorf("%s:\n got %s\nwant %s", url, got, plain)
		}
	}
	got, err := ddl.Format(ctx, conn, table(`'http://u:pw@h/x?q=1'`))
	if err != nil {
		t.Fatal(err)
	}
	if want := "'http://u:[HIDDEN]@h/x?q=1'"; !strings.Contains(got, want) {
		t.Errorf("a password: %s, want %s", got, want)
	}
	k := &ddl.Canonicalizer{Conn: conn}
	a := "CREATE TABLE u (id UInt64 DEFAULT (1 + 2)) ENGINE = URL('http://h/x?dataset=orders', CSV)"
	b := "CREATE TABLE u (id UInt64 DEFAULT 1 + 2) ENGINE = URL('http://h/x?dataset=customers', CSV)"
	if same, err := k.Same(ctx, a, b); err != nil || same {
		t.Errorf("Same of two datasets = %v, %v", same, err)
	}
	if same, err := k.Same(ctx, a, a); err != nil || !same {
		t.Errorf("Same of one URL = %v, %v", same, err)
	}
}
