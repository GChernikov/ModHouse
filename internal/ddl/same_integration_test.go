//go:build integration

package ddl_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
	"github.com/gchernikov/modhouse/internal/ddl"
)

// Same: parentheses that 26.x keeps as written and 25.x drops are equal when the server
// parses both into the same AST; parentheses that change the meaning, and values the AST
// hides (SETTINGS), are differences.
func TestSame(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	k := &ddl.Canonicalizer{Conn: chtest.Open(t, env)}
	view := "CREATE VIEW v\nAS SELECT %s AS r\nFROM t\nSETTINGS max_threads = %d"
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"if(a = 1, 1, (if(b = 0, 1, b)))", "if(a = 1, 1, if(b = 0, 1, b))", true},
		{"arrayMap((x -> (x + 1)), arr)", "arrayMap(x -> x + 1, arr)", true},
		{"(a + 1) * 2", "a + 1 * 2", false},
		{"((a, b))", "(a, b)", true},
		{"tuple((a))", "tuple(a)", true},
	} {
		for _, threads := range []int{2, 3} {
			got, err := k.Same(context.Background(), fmt.Sprintf(view, c.a, 2), fmt.Sprintf(view, c.b, threads))
			if err != nil {
				t.Fatal(err)
			}
			if want := c.same && threads == 2; got != want {
				t.Errorf("Same(%s, %s; max_threads 2, %d) = %v, want %v", c.a, c.b, threads, got, want)
			}
		}
	}
}
