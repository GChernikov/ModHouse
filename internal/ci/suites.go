package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The suites of go test against an environment (CONTRIBUTING.md, "CI").
const (
	// SuiteIntegration: every package that touches ClickHouse (build tag integration).
	SuiteIntegration = "integration"
	// SuiteFault: the partial ON CLUSTER test and the faults of a run of the binary
	// (TestFaults: a signal, Keeper paused, the lock taken over, a statement killed, the
	// server restarted), the replica down test in the replicated topology; they stop
	// servers, so they run alone, after the others. A single server runs the faults of
	// its lock (TestFaults without the cases of Keeper and replicas).
	SuiteFault = "fault"
	// SuiteE2E: the modhouse binary (build tag e2e).
	SuiteE2E = "e2e"
	// SuiteCorpus: the foreign schemas of the corpus (docs/research/CORPUS.md).
	SuiteCorpus = "corpus"
)

// suites are the suites in the order they run.
var suites = []string{SuiteIntegration, SuiteFault, SuiteE2E, SuiteCorpus}

// defaultSuites are the suites of an environment of the matrix: the replicated topology
// runs its own tests (TestReplicated…, the fault test of a replica down), not the
// suites written for ON CLUSTER.
func defaultSuites(e Env) []string {
	if e.Topology == topoReplicated {
		return []string{SuiteIntegration, SuiteFault}
	}

	return []string{SuiteIntegration, SuiteFault, SuiteE2E}
}

// parseSuites checks a comma-separated list of suites and puts it in running order.
func parseSuites(s string) ([]string, error) {
	var out []string
	for name := range strings.SplitSeq(s, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.Contains(suites, name) {
			return nil, fmt.Errorf("%w: unknown suite %q (want %s)", errUsage, name, strings.Join(suites, ", "))
		}
		out = append(out, name)
	}
	slices.SortStableFunc(out, func(a, b string) int { return slices.Index(suites, a) - slices.Index(suites, b) })

	return slices.Compact(out), nil
}

// Tests are the options of the go test runs of a suite.
type Tests struct {
	// Bin is the modhouse binary of the e2e suite.
	Bin string
	// Cover writes coverage: the profile of a go test run into CoverDir/<name>.out, the
	// e2e binary (built with -cover) into CoverDir/e2e.
	CoverDir string
	Race     bool
}

// RunSuite runs a suite against the environment (already up).
func (r *Runner) RunSuite(ctx context.Context, e Env, suite string, t Tests) error {
	env := e.TestEnv(r.Root)
	cover := func(name string) []string {
		if t.CoverDir == "" {
			return nil
		}

		return []string{"-coverpkg=./...", "-coverprofile=" + filepath.Join(t.CoverDir, name+".out")}
	}
	race := func() []string {
		if t.Race && t.CoverDir == "" {
			return []string{"-race"}
		}

		return nil
	}
	var args []string
	switch suite {
	case SuiteIntegration:
		var only []string
		if e.Topology == topoReplicated {
			only = []string{"-run", "^TestReplicated"}
		}
		if os.Getenv("MODHOUSE_AST_MATRIX") == "1" {
            args = []string{"test", "-tags", "integration,astresearch", "-count=1", "-timeout", "20m", "-v", "-run", "^(TestRefreshParams|TestRefreshKeepsSchemaPlaceholders|TestPortableDump|TestPortableDumpHiddenViewArg|TestURLQueryCompared|TestLockErrorHidesValues)$", "./internal/engine"}
            env = append(env, "MODHOUSE_AST_BIND="+os.Getenv("MODHOUSE_AST_BIND"), "MODHOUSE_AST_HISTORY="+os.Getenv("MODHOUSE_AST_HISTORY"), "MODHOUSE_AST_SPANS="+os.Getenv("MODHOUSE_AST_SPANS"), "MODHOUSE_AST_CONSUMERS="+os.Getenv("MODHOUSE_AST_CONSUMERS"))
        } else {
            args = slices.Concat([]string{"test"}, race(), []string{"-tags", "integration", "-count=1"},
                cover(e.Topology), only, []string{"./..."})
        }
	case SuiteFault:
		if e.Topology == topoReplicated {
			args = slices.Concat([]string{"test", "-tags", "integration,fault", "-count=1"}, cover(e.Topology+"-fault"),
				[]string{"-run", "^TestReplicaDown$", "./internal/engine"})

			break
		}
		r.Logf("--- suite fault on %s", e.Name())
		err := r.Run(ctx, env, "go", slices.Concat([]string{"test", "-tags", "integration,fault", "-count=1"},
			cover(e.Topology+"-fault"), []string{"-run", "^TestPartialOnCluster$", "./internal/engine"})...)
		if t.Bin == "" {
			return errors.Join(err, fmt.Errorf("%w: suite fault: no modhouse binary (Tests.Bin)", errUsage))
		}

		env = append(env, "MODHOUSE_BIN="+t.Bin)
		if t.CoverDir != "" {
			env = append(env, "GOCOVERDIR="+filepath.Join(t.CoverDir, "e2e"))
		}

		return errors.Join(err, r.Run(ctx, env, "go",
			"test", "-tags", "e2e,fault", "-count=1", "-timeout", "20m", "-run", "^TestFaults$", "./e2e/"))
	case SuiteE2E:
		if t.Bin == "" {
			return fmt.Errorf("%w: suite e2e: no modhouse binary (Tests.Bin)", errUsage)
		}
		env = append(env, "MODHOUSE_BIN="+t.Bin)
		if t.CoverDir != "" {
			env = append(env, "GOCOVERDIR="+filepath.Join(t.CoverDir, "e2e"))
		}
		shopBase, err := r.shopBaseEnv(ctx)
		if err != nil {
			return err
		}
		env = append(env, shopBase...)
		args = []string{"test", "-tags", "e2e", "-count=1", "./e2e/...", "./examples/"}
	case SuiteCorpus:
		args = slices.Concat([]string{"test", "-tags", "integration,corpus", "-count=1", "-timeout", "45m", "-v"},
			cover("corpus"), []string{"-run", "^TestCorpus$", "./internal/engine"})
	default:
		return fmt.Errorf("%w: unknown suite %q", errUsage, suite)
	}
	r.Logf("--- suite %s on %s", suite, e.Name())

	return r.Run(ctx, env, "go", args...)
}

// shopBaseEnv is the base of check of the e2e test of the shop, as project: examples
// compares with (exampleBase): none when MODHOUSE_EXAMPLES_BASE_REF is not set.
func (r *Runner) shopBaseEnv(ctx context.Context) ([]string, error) {
	base := os.Getenv("MODHOUSE_EXAMPLES_BASE_REF")
	if base == "" {
		return nil, nil
	}
	shopBase, err := r.exampleBase(ctx, "shop", base)
	if err != nil {
		return nil, err
	}

	return []string{"MODHOUSE_EXAMPLES_BASE_REF=" + shopBase}, nil
}

// Build builds the modhouse binary into out as `make build` does: static, with the
// version of git describe (cover: instrumented for coverage).
func (r *Runner) Build(ctx context.Context, out string, cover bool) error {
	version := "dev"
	cmd := exec.CommandContext(ctx, "git", "describe", "--tags", "--always", "--dirty")
	cmd.Dir = r.Root
	if b, err := cmd.Output(); err == nil {
		version = strings.TrimSpace(string(b))
	}
	args := []string{"build"}
	if cover {
		args = append(args, "-cover", "-coverpkg=./...")
	}
	args = append(args, "-ldflags", "-s -w -X github.com/gchernikov/modhouse/internal/engine.Version="+version,
		"-o", out, "./cmd/modhouse")

	return r.Run(ctx, []string{"CGO_ENABLED=0"}, "go", args...)
}

// RunEnv brings an environment up, runs the suites against it, prints the logs of the
// servers when one fails and brings it down whatever happens.
func (r *Runner) RunEnv(ctx context.Context, e Env, run []string, t Tests) (err error) {
	defer func() {
		if err != nil {
			e.Logs(ctx, r)
		}
		err = errors.Join(err, e.Down(ctx, r))
	}()
	if err := e.Up(ctx, r); err != nil {
		return err
	}
	var errs []error
	for _, s := range run {
		if err := r.RunSuite(ctx, e, s, t); err != nil {
			errs = append(errs, fmt.Errorf("suite %s: %w", s, err))
		}
	}

	return errors.Join(errs...)
}
