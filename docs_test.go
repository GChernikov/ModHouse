package modhouse_test

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// mdLink matches the target of a Markdown link: [text](target#anchor).
var mdLink = regexp.MustCompile(`\]\(([^)#\s]+)(#[^)]*)?\)`)

// TestDocsLinksStayInside: a relative link of a page of docs/ points into docs/. The site
// is built from docs/ (zensical.toml), so a link out of it is broken there, and the build
// does not report a link to a file that is not a page; a file of the repository outside
// docs/ is linked by its address on GitHub.
func TestDocsLinksStayInside(t *testing.T) {
	err := filepath.WalkDir("docs", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
				target := m[1]
				if strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
					continue
				}
				if full := path.Join(path.Dir(filepath.ToSlash(p)), target); !strings.HasPrefix(full, "docs/") {
					t.Errorf("%s:%d: link %s leaves docs/: link it by its address on GitHub", p, i+1, target)
				}
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
