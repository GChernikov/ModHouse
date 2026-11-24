//go:build integration

package modtest

import (
	"flag"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

var update = flag.Bool("update", false, "rewrite testdata/output/want.csv")

// TestOutputText: with outputSettings every type prints the same text on every release
// of the matrix and under a profile that changes the output (docs/spec/TESTS_FORMAT.md,
// "Output"; SERVER_CONFIG=odd).
func TestOutputText(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	if env.HTTPURL == "" {
		t.Skip("MODHOUSE_TEST_HTTP_URL is not set")
	}
	u, err := url.Parse(env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	h := &HTTP{URL: env.HTTPURL, User: u.User.Username(), Password: pw}
	query, err := os.ReadFile("testdata/output/query.sql")
	if err != nil {
		t.Fatal(err)
	}
	got, err := h.text(t.Context(), strings.TrimPrefix(u.Path, "/"), string(query))
	if err != nil {
		t.Fatal(err)
	}
	const golden = "testdata/output/want.csv"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the output differs from %s:\n got: %q\nwant: %q", golden, got, want)
	}
}
