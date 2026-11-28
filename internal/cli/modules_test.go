package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRepositoryRoot: the files of modules_dir are read inside the nearest folder with
// .git above it (a folder, or the file of a submodule or a worktree), modules_dir itself
// without one.
func TestRepositoryRoot(t *testing.T) {
	dir := t.TempDir()
	modules := filepath.Join(dir, "repo", "project", "modules")
	if err := os.MkdirAll(modules, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := repositoryRoot(modules); got != modules { // no .git above the temporary folder
		t.Fatalf("no repository: %s", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "repo", ".git"), []byte("gitdir: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := repositoryRoot(modules); got != filepath.Join(dir, "repo") {
		t.Fatalf("a .git file: %s", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "repo", "project", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := repositoryRoot(modules); got != filepath.Join(dir, "repo", "project") {
		t.Fatalf("the nearest .git: %s", got)
	}
}
