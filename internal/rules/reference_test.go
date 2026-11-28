package rules

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/project"
)

// backquoted matches a name in backquotes.
var backquoted = regexp.MustCompile("`([a-z_]+)`")

// TestRulesReference: docs/spec/CONFIG.md, "Rules", lists exactly the checks of the
// registry: the project errors, every rule in the row of its default level, and the model
// checks in their table (the rules disabled by default but naming and layer_order). A
// rule added, removed or given another default level changes the reference with it.
func TestRulesReference(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/CONFIG.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(spec), "\n### Rules\n")
	if !ok {
		t.Fatal(`docs/spec/CONFIG.md: no section "Rules"`)
	}
	section, _, _ = strings.Cut(section, "\n### ")

	_, errorsText, _ := strings.Cut(section, "- **Project errors**")
	errorsText, _, _ = strings.Cut(errorsText, "\n- ")
	_, errorsText, _ = strings.Cut(errorsText, "They are ")
	want := make([]string, 0, len(ProjectErrors()))
	for _, r := range ProjectErrors() {
		want = append(want, r.Name())
	}
	equalNames(t, "project errors", names(errorsText), want)

	byLevel := map[Level][]string{}
	for _, name := range append(ruleNames(), project.RuleModuleDependencies) {
		byLevel[DefaultLevel(name)] = append(byLevel[DefaultLevel(name)], name)
	}
	for _, level := range Levels {
		row := regexp.MustCompile("(?m)^\\| `" + string(level) + "` \\| (.*) \\|$").FindStringSubmatch(section)
		if row == nil {
			t.Errorf("docs/spec/CONFIG.md, Rules: no row of level %s", level)

			continue
		}
		got := names(row[1])
		if level == LevelDisabled {
			_, model, _ := strings.Cut(section, "**Model checks**")
			for _, m := range regexp.MustCompile("(?m)^\\| `([a-z_]+)` \\|").FindAllStringSubmatch(model, -1) {
				got = append(got, m[1])
			}
		}
		equalNames(t, "rules of default level "+string(level), got, byLevel[level])
	}
}

func ruleNames() []string {
	out := make([]string, 0, len(All()))
	for _, r := range All() {
		out = append(out, r.Name())
	}

	return out
}

func names(text string) []string {
	found := backquoted.FindAllStringSubmatch(text, -1)
	out := make([]string, 0, len(found))
	for _, m := range found {
		out = append(out, m[1])
	}

	return out
}

func equalNames(t *testing.T, what string, got, want []string) {
	t.Helper()
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("docs/spec/CONFIG.md, Rules: %s %v, the registry %v", what, got, want)
	}
}

// TestRuleExamplesCover: docs/spec/RULES.md has a section for every check of the registry
// (a heading "### `<name>`") and none for another name; the checks still without an
// example are listed in the log (the examples run in e2e/examples_e2e_test.go).
func TestRuleExamplesCover(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/RULES.md")
	if err != nil {
		t.Fatal(err)
	}
	sections := regexp.MustCompile("(?m)^### `([a-z_]+)`$").FindAllStringSubmatchIndex(string(spec), -1)
	got := make([]string, 0, len(sections))
	var missing []string
	for i, m := range sections {
		name := string(spec[m[2]:m[3]])
		got = append(got, name)
		end := len(spec)
		if i+1 < len(sections) {
			end = sections[i+1][0]
		}
		if !strings.Contains(string(spec[m[1]:end]), "\n```txtar\n") {
			missing = append(missing, name)
		}
	}
	want := append(ruleNames(), project.RuleModuleDependencies)
	for _, r := range ProjectErrors() {
		want = append(want, r.Name())
	}
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("docs/spec/RULES.md: sections %v, the registry %v", got, want)
	}
	if len(missing) > 0 {
		t.Logf("docs/spec/RULES.md: %d check(s) without an example: %s", len(missing), strings.Join(missing, ", "))
	}
}
