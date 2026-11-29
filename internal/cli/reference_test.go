package cli_test

import (
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/gchernikov/modhouse/internal/cli"
)

// TestCommandsReference: the commands of docs/spec/CLI.md (a heading "## <command>" each,
// in lower case, unlike the other sections) are the commands of modhouse, so the reference neither misses one nor
// describes one that does not exist.
func TestCommandsReference(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/CLI.md")
	if err != nil {
		t.Fatal(err)
	}
	headings := regexp.MustCompile(`(?m)^## ([a-z][a-z ]*?)$`).FindAllStringSubmatch(string(spec), -1)
	documented := make([]string, 0, len(headings))
	for _, m := range headings {
		documented = append(documented, m[1])
	}
	slices.Sort(documented)
	commands := slices.Sorted(slices.Values(cli.Commands()))
	if !slices.Equal(documented, commands) {
		t.Errorf("the commands of docs/spec/CLI.md %v, of modhouse %v", documented, commands)
	}
}
