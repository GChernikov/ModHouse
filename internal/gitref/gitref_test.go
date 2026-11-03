package gitref_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/gchernikov/modhouse/internal/gitref"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{
		"-C", dir, "-c", "user.name=t", "-c",
		"user.email=t@example.com",
	}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFS(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	run(t, repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(repo, "README"), "x")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-q", "-m", "empty")
	run(t, repo, "tag", "before")

	modules := filepath.Join(repo, "dwh", "modules")
	write(t, filepath.Join(modules, "core", "schema", "01_table", "a.sql"), "v1")
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-q", "-m", "a")
	run(t, repo, "tag", "base")
	write(t, filepath.Join(modules, "core", "schema", "01_table", "a.sql"), "v2 uncommitted")

	fsys, err := gitref.FS(t.Context(), modules, "base")
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(fsys, "core/schema/01_table/a.sql")
	if err != nil || string(data) != "v1" {
		t.Fatalf("file at base: %q, %v", data, err)
	}

	empty, err := gitref.FS(t.Context(), modules, "before")
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := fs.ReadDir(empty, "."); err != nil || len(entries) != 0 {
		t.Fatalf("directory absent at ref: %v, %v", entries, err)
	}

	if _, err := gitref.FS(t.Context(), modules, "no-such-ref"); err == nil {
		t.Fatal("unknown ref accepted")
	}
}
