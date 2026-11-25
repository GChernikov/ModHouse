package modhouse_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestStarterCI checks the CI files of examples/starter, which no CI of this repository
// runs (GitHub runs no workflow of a subfolder): each is YAML, and every file a jq
// command reads (-f PATH) exists.
func TestStarterCI(t *testing.T) {
	dir := filepath.Join("examples", "starter")
	jqFile := regexp.MustCompile(`jq [^\n]*-f (\S+)`)
	for _, name := range []string{".github/workflows/schema.yml", ".gitlab-ci.yml"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		refs := jqFile.FindAllSubmatch(data, -1)
		if len(refs) == 0 {
			t.Errorf("%s: no jq command", name)
		}
		for _, m := range refs {
			if _, err := os.Stat(filepath.Join(dir, string(m[1]))); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}
