package rules

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/project"
)

// TestRulesReference: docs/spec/RULES.md gives every check its default level, the line
// "**Default level:**" under its heading: "project error" for the project errors of the
// registry, else the default level of the rule. A rule added, removed or given another
// default level changes the reference with it (TestRuleExamplesCover holds the sections
// to the registry).
func TestRulesReference(t *testing.T) {
	spec, err := os.ReadFile("../../docs/spec/RULES.md")
	if err != nil {
		t.Fatal(err)
	}
	levels := regexp.MustCompile("(?m)^### `([a-z_]+)`\n\n\\*\\*Default level:\\*\\* (project error|`([a-z]+)`)").
		FindAllStringSubmatch(string(spec), -1)
	var errorsGot []string
	byLevel := map[Level][]string{}
	for _, m := range levels {
		if m[2] == "project error" {
			errorsGot = append(errorsGot, m[1])

			continue
		}
		byLevel[Level(m[3])] = append(byLevel[Level(m[3])], m[1])
	}
	want := make([]string, 0, len(ProjectErrors()))
	for _, r := range ProjectErrors() {
		want = append(want, r.Name())
	}
	equalNames(t, "project errors", errorsGot, want)

	wantByLevel := map[Level][]string{}
	for _, name := range append(ruleNames(), project.RuleModuleDependencies) {
		wantByLevel[DefaultLevel(name)] = append(wantByLevel[DefaultLevel(name)], name)
	}
	for _, level := range Levels {
		equalNames(t, "rules of default level "+string(level), byLevel[level], wantByLevel[level])
	}
}

func ruleNames() []string {
	out := make([]string, 0, len(All()))
	for _, r := range All() {
		out = append(out, r.Name())
	}

	return out
}

func equalNames(t *testing.T, what string, got, want []string) {
	t.Helper()
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("docs/spec/RULES.md: %s %v, the registry %v", what, got, want)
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
