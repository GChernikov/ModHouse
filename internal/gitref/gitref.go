// Package gitref reads a directory of a git working tree as it was at a ref (CLI only;
// the library compares fs.FS values and knows nothing about git).
package gitref

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"strings"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// errUnknownRef is returned for a ref that is not a commit of the repository.
var errUnknownRef = errcode.New("git_ref_unknown", "unknown git ref")

// FS returns the content of dir (a directory inside a git working tree) at ref. A
// directory that does not exist at ref is an empty fs.FS.
func FS(ctx context.Context, dir, ref string) (fs.FS, error) {
	if strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("%w %q", errUnknownRef, ref)
	}
	out, err := git(ctx, dir, "rev-parse", "--show-prefix")
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimSuffix(strings.TrimSpace(string(out)), "/")
	commit, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("%w %q (CI needs the full history, e.g. fetch-depth: 0)", errUnknownRef, ref)
	}
	spec := strings.TrimSpace(string(commit)) + ":" + prefix
	if _, err := git(ctx, dir, "cat-file", "-e", spec); err != nil {
		return fstest.MapFS{}, nil //nolint:nilerr // absent at ref = empty
	}
	top, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	archive, err := git(ctx, strings.TrimSpace(string(top)), "archive", "--format=tar", spec)
	if err != nil {
		return nil, err
	}

	return untar(archive)
}

func untar(data []byte) (fstest.MapFS, error) {
	out := fstest.MapFS{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read git archive: %w", err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("read git archive: %w", err)
		}
		out[path.Clean(h.Name)] = &fstest.MapFile{Data: content, Mode: 0o644}
	}
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}

	return out, nil
}
