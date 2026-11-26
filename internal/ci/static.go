package main

import (
	"bytes"
	"context"
	"fmt"
)

// buildTags are every build tag of the tests (as run.build-tags of .golangci.yml): code
// only a test of a suite calls is not dead.
const buildTags = "integration,e2e,cross,fault,corpus"

// Deadcode fails when a function is called by no code, not even a test (go tool
// deadcode -test, the version of go.mod): unused of golangci-lint does not see an
// exported one. deadcode exits 0 with findings, so its output decides.
func (r *Runner) Deadcode(ctx context.Context) error {
	var out bytes.Buffer
	rr := &Runner{Root: r.Root, Out: &out}
	if err := rr.Run(ctx, nil, "go", "tool", "deadcode", "-test", "-tags", buildTags, "./..."); err != nil {
		_, _ = r.Out.Write(out.Bytes())

		return err
	}
	if out.Len() > 0 {
		_, _ = r.Out.Write(out.Bytes())

		return fmt.Errorf("%w: deadcode: functions nothing calls (delete them)", errFailed)
	}

	return nil
}
