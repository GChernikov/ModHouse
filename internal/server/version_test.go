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
		{"26.11.1.1", false, true},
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
// nightly, except head), and the Makefile runs the pull-request matrix locally.
func TestTestedIsTheMatrix(t *testing.T) {
	releases := func(path string, re *regexp.Regexp) []string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s: no match for %s", path, re)
		}
		return regexp.MustCompile(`\d+\.\d+`).FindAllString(string(m[1]), -1)
	}
	yaml := regexp.MustCompile(`clickhouse: \[([^\]]*)\]`)
	pr := releases("../../.github/workflows/ci.yml", yaml)
	nightly := releases("../../.github/workflows/nightly.yml", yaml)
	got := slices.Sorted(slices.Values(append(slices.Clone(pr), nightly...)))
	want := slices.Sorted(slices.Values(Tested))
	if !slices.Equal(got, want) {
		t.Errorf("CI matrix %v, server.Tested %v", got, want)
	}
	local := releases("../../Makefile", regexp.MustCompile(`(?m)^CI_VERSIONS\s*\?=(.*)$`))
	if !slices.Equal(local, pr) {
		t.Errorf("Makefile CI_VERSIONS %v, ci.yml %v", local, pr)
	}
	if !slices.Contains(pr, MinVersion) {
		t.Errorf("MinVersion %s is not in the pull-request matrix %s", MinVersion, strings.Join(pr, " "))
	}
}
