package server

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestUnsupported(t *testing.T) {
	for _, tc := range []struct {
		version     string
		unsupported bool
		untested    bool
	}{
		{"24.8.14.39", true, true},
		{"25.3.14.14", true, true},
		{"25.5.3.75", false, false},
		{"25.6.1.1", false, true},
		{"26.3.62.3", false, false},
		{"26.10.3.7", false, false},
		{"26.11.8.18", false, false},
		{"26.12.1.1", false, true},
		{"27.1.1.1", false, true},
		{"nonsense", true, true},
	} {
		i := &Info{Version: tc.version}
		if got := i.Unsupported() != ""; got != tc.unsupported {
			t.Errorf("%s: unsupported %v, want %v (%s)", tc.version, got, tc.unsupported, i.Unsupported())
		}
		if got := i.Untested(); got != tc.untested {
			t.Errorf("%s: untested %v, want %v", tc.version, got, tc.untested)
		}
	}
	if !OtherMajor("25.8.1.1", "26.8.2.3") || OtherMajor("26.3.1.1", "26.10.1.1") || OtherMajor("", "26.1") {
		t.Error("OtherMajor compares major numbers")
	}
	if !Older("25.10", "26.3") || Older("26.10", "26.9") || Older("26.3", "26.3") {
		t.Error("Older compares releases numerically")
	}
}

// TestTestedIsTheMatrix: Tested equals the releases of the CI matrix (pull requests and
// nightly, except head), listed once in internal/ci (matrix.go) for the workflows and
// for `local`.
func TestTestedIsTheMatrix(t *testing.T) {
	b, err := os.ReadFile("../ci/matrix.go")
	if err != nil {
		t.Fatal(err)
	}
	releases := func(name string) []string {
		t.Helper()
		m := regexp.MustCompile(name + `\s*=\s*\[\]string\{([^}]*)\}`).FindSubmatch(b)
		if m == nil {
			t.Fatalf("internal/ci/matrix.go: no %s", name)
		}
		return regexp.MustCompile(`\d+\.\d+`).FindAllString(string(m[1]), -1)
	}
	pr := releases("prVersions")
	got := slices.Sorted(slices.Values(append(slices.Clone(pr), releases("nightlyVersions")...)))
	want := slices.Sorted(slices.Values(Tested))
	if !slices.Equal(got, want) {
		t.Errorf("CI matrix %v, server.Tested %v", got, want)
	}
	if !slices.Contains(pr, MinVersion) {
		t.Errorf("MinVersion %s is not in the pull-request matrix %s", MinVersion, strings.Join(pr, " "))
	}
}

// TestTestedIsDocumented: the table of docs/spec/VERSIONS.md, "Tested releases", and the
// "Tested versions" list on the landing (theme/home.html) list the releases of Tested,
// so the documentation cannot disagree with what the CI runs.
func TestTestedIsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/spec/VERSIONS.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "## Tested releases\n")
	if !ok {
		t.Fatal(`docs/spec/VERSIONS.md: no section "Tested releases"`)
	}
	section, _, _ = strings.Cut(section, "\n#")
	rows := regexp.MustCompile(`(?m)^\| (\d+\.\d+) \|`).FindAllStringSubmatch(section, -1)
	got := make([]string, 0, len(rows))
	for _, m := range rows {
		got = append(got, m[1])
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(Tested))
	if !slices.Equal(got, want) {
		t.Errorf("docs/spec/VERSIONS.md lists %v, server.Tested %v", got, want)
	}

	landing, err := os.ReadFile("../../theme/home.html")
	if err != nil {
		t.Fatal(err)
	}
	// Check the visible list, not version numbers elsewhere on the landing.
	shown := regexp.MustCompile(`<span class="tested-releases">([^<]*)</span>`).FindAllStringSubmatch(string(landing), -1)
	if len(shown) != 1 {
		t.Fatalf("theme/home.html: want one tested-releases list, got %d", len(shown))
	}
	got = got[:0]
	version := regexp.MustCompile(`^\d+\.\d+$`)
	for _, value := range strings.Split(shown[0][1], "·") {
		v := strings.TrimSpace(value)
		if !version.MatchString(v) {
			t.Fatalf("theme/home.html: invalid tested release %q", v)
		}
		got = append(got, v)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("theme/home.html shows %v, server.Tested %v", got, want)
	}
}
