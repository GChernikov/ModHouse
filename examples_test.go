package modhouse_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

// TestPlaybookTemplates checks that every SQL block of the migration playbook marked
// with the path of a migration of examples/shop is that file, as it is: the CI runs the
// migrations of the example down and up again, so the templates are what it runs.
func TestPlaybookTemplates(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("docs", "guides", "MIGRATION_PLAYBOOK.md"))
	if err != nil {
		t.Fatal(err)
	}
	marked := regexp.MustCompile("(?s)<!-- (examples/shop/\\S+\\.sql) -->\\n( *)```sql\\n(.*?)\\n *```")
	blocks := marked.FindAllSubmatch(doc, -1)
	if len(blocks) < 10 {
		t.Fatalf("%d marked blocks in the playbook", len(blocks))
	}
	for _, b := range blocks {
		path, indent := string(b[1]), string(b[2])
		lines := strings.Split(string(b[3]), "\n")
		for i, l := range lines {
			lines[i] = strings.TrimPrefix(l, indent)
		}
		file, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)

			continue
		}
		if got, want := strings.Join(lines, "\n"), strings.TrimRight(string(file), "\n"); got != want {
			t.Errorf("the playbook block of %s is not the file:\n%s", path, got)
		}
	}
}
