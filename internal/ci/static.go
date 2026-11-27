package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
)

// buildTags are every build tag of the tests (as run.build-tags of .golangci.yml): code
// only a test of a suite calls is not dead.
const buildTags = "integration,e2e,cross,fault,corpus"

// Deadcode fails when a function is called by no code, not even a test (go tool
// deadcode -test, the version of go.mod): unused of golangci-lint does not see an
// exported one. deadcode exits 0 with findings, so its output decides.
func (r *Runner) Deadcode(ctx context.Context) error {
	out, err := r.output(ctx, "go", "tool", "deadcode", "-test", "-tags", buildTags, "./...")
	if err != nil {
		return err
	}
	if out != "" {
		r.Logf("%s", out)

		return fmt.Errorf("%w: deadcode: functions nothing calls (delete them)", errFailed)
	}

	return nil
}

// fuzzTime is how long Fuzz searches each target.
const fuzzTime = "30s"

// Fuzz searches each fuzz test of the module (go test -list) for fuzzTime with one
// worker, so that it runs beside the environments of the group full. A failing input
// is written to testdata/fuzz of its package: committed, every go test runs it.
// Minimization is off (-fuzzminimizetime 0): the fuzzer minimizes every new interesting
// input for up to a minute, so a run of fuzzTime spent most of it there, and one that
// ended in a minimization failed with "context deadline exceeded" and no input. A
// failing input is written as found, longer than it could be; a failure without one is
// a target that hangs.
func (r *Runner) Fuzz(ctx context.Context) error {
	out, err := r.output(ctx, "go", "test", "-list", "^Fuzz", "./...")
	if err != nil {
		return err
	}
	var (
		errs  []error
		names []string
	)
	for sc := bufio.NewScanner(strings.NewReader(out)); sc.Scan(); {
		f := strings.Fields(sc.Text())
		switch {
		case len(f) == 1 && strings.HasPrefix(f[0], "Fuzz"):
			names = append(names, f[0])
		case len(f) >= 2 && f[0] == "ok":
			for _, n := range names {
				errs = append(errs, r.Run(ctx, nil, "go", "test", "-run", "^$", "-fuzz", "^"+n+"$",
					"-fuzztime", fuzzTime, "-fuzzminimizetime", "0", "-parallel", "1", f[1]))
			}
			names = nil
		}
	}

	return errors.Join(errs...)
}

// output runs a command and returns its output; on a failure the output goes to r.Out.
func (r *Runner) output(ctx context.Context, name string, args ...string) (string, error) {
	var b bytes.Buffer
	if err := (&Runner{Root: r.Root, Out: &b}).Run(ctx, nil, name, args...); err != nil {
		_, _ = r.Out.Write(b.Bytes())

		return "", err
	}

	return strings.TrimSpace(b.String()), nil
}
