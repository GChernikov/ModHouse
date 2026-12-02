package cli_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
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

// TestCommandsOverview: the overview of docs/spec/CLI.md lists every command once, each
// linked to its card.
func TestCommandsOverview(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/CLI.md")
	if err != nil {
		t.Fatal(err)
	}
	_, overview, ok := strings.Cut(string(spec), "\n## Overview\n")
	if !ok {
		t.Fatal("docs/spec/CLI.md has no section ## Overview")
	}
	overview, _, _ = strings.Cut(overview, "\n## ")
	rows := regexp.MustCompile("(?m)^\\|[^|]*\\| \\[`([a-z ]+)`\\]\\(#([a-z-]+)\\) \\|").
		FindAllStringSubmatch(overview, -1)
	listed := make([]string, 0, len(rows))
	for _, m := range rows {
		if want := strings.ReplaceAll(m[1], " ", "-"); m[2] != want {
			t.Errorf("the overview links %s to #%s, want #%s", m[1], m[2], want)
		}
		listed = append(listed, m[1])
	}
	slices.Sort(listed)
	commands := slices.Sorted(slices.Values(cli.Commands()))
	if !slices.Equal(listed, commands) {
		t.Errorf("the overview of docs/spec/CLI.md lists %v, modhouse has %v", listed, commands)
	}
}

// TestCommandExamples: every command line of the examples of docs/spec/CLI.md (a line of a
// bash block that starts with modhouse) names a command with flags and arguments it takes.
func TestCommandExamples(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/CLI.md")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, block := range regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(string(spec), -1) {
		for line := range strings.SplitSeq(block[1], "\n") {
			line, _, _ = strings.Cut(line, " #")
			args := strings.Fields(line)
			if len(args) == 0 || args[0] != "modhouse" {
				continue
			}
			for i, a := range args {
				args[i] = strings.Trim(a, `"'`)
			}
			n++
			if _, err := cli.ParseCommand(args[1:]); err != nil {
				t.Errorf("docs/spec/CLI.md: %q: %v", line, err)
			}
		}
	}
	if n < len(cli.Commands()) {
		t.Errorf("docs/spec/CLI.md: %d example(s), fewer than the commands", n)
	}
}

// TestCommandsPurpose: the first line of the card of a command in docs/spec/CLI.md is the
// description --help shows, with a full stop and names in backquotes.
func TestCommandsPurpose(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/CLI.md")
	if err != nil {
		t.Fatal(err)
	}
	first := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^## ([a-z][a-z ]*?)\n\n(.+)$`).FindAllStringSubmatch(string(spec), -1) {
		first[m[1]] = strings.ReplaceAll(m[2], "`", "")
	}
	for name, short := range cli.Shorts() {
		if first[name] != short+"." {
			t.Errorf("docs/spec/CLI.md, %s: the card begins %q, --help says %q", name, first[name], short)
		}
	}
}
