package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
)

// TestRenderPathThroughLink: schema render writes no file into schema/ of a module, also
// when the working directory is a symbolic link to the project.
func TestRenderPathThroughLink(t *testing.T) {
	dir := t.TempDir()
	project, link := filepath.Join(dir, "project"), filepath.Join(dir, "link")
	if err := os.MkdirAll(filepath.Join(project, "modules", "m", "schema"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "modules", "m", "module.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	for _, wd := range []string{project, link} {
		t.Chdir(wd)
		eng, err := engine.New(nil, os.DirFS("modules"))
		if err != nil {
			t.Fatal(err)
		}
		c := &config.Config{ModulesDir: "modules", Path: "modhouse.yaml"}
		if err := checkRenderPath(c, eng, "modules/m/schema/out.sql"); !errors.Is(err, errUsage) {
			t.Errorf("in %s: want a usage error, got %v", wd, err)
		}
		if err := checkRenderPath(c, eng, "out.sql"); err != nil {
			t.Errorf("in %s: outside the modules: %v", wd, err)
		}
	}
}
