package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The matrix of the library CI (CONTRIBUTING.md, "Releases"; docs/DESIGN.md, "Support"):
// the one place that lists the releases, read by the workflows (`matrix`) and by
// `local`.
var (
	// prVersions run on every pull request: production of the first user (25.5), the
	// LTS releases and the latest stable.
	prVersions = []string{"25.5", "26.3", "26.8", "26.10"}
	// nightlyVersions run every night: the other releases still supported, and head as
	// an early warning (its failures do not fail the run).
	nightlyVersions = []string{"25.8", "26.9", "head"}
	topologies      = []string{topoCluster, topoSingle}
	// serverConfigs: the suite on servers whose settings and default profile differ from
	// the defaults (docker/odd, docker/eager).
	serverConfigs = []Env{
		{Config: configOdd, Version: "25.5", Topology: topoCluster},
		{Config: configEager, Version: "26.10", Topology: topoSingle},
	}
	// localCorpus is the corpus of `local`: two releases, both topologies (pull
	// requests run it on every release).
	localCorpus = []Env{
		{Version: "26.3", Topology: topoCluster},
		{Version: "26.3", Topology: topoSingle},
		{Version: "26.10", Topology: topoCluster},
		{Version: "26.10", Topology: topoSingle},
	}
	// nightlyCross are the sets of releases of the nightly cross-version test.
	nightlyCross = [][]string{{"25.5", "25.8", "26.9"}, {"25.5", "26.10", "head"}}
)

// optional reports whether a failure on the release does not fail the run (head).
func optional(version string) bool { return version == "head" }

// Kind of a job of `local`.
const (
	kindMatrix   = "matrix"
	kindCorpus   = "corpus"
	kindExamples = "examples"
	kindCross    = "cross"
)

// Job is one environment of `local`.
type Job struct {
	Kind     string
	Env      Env
	Versions []string // cross
}

// Name describes the job for a person.
func (j Job) Name() string {
	switch j.Kind {
	case kindCorpus:
		return "corpus, " + j.Env.Name()
	case kindExamples:
		return "examples/shop"
	case kindCross:
		return "cross-version schema.lock"
	default:
		return j.Env.Name()
	}
}

// log is the file name of the log of the job in .ci-local/.
func (j Job) log() string {
	switch j.Kind {
	case kindExamples:
		return "examples-shop.log"
	case kindCross:
		return "cross-versions.log"
	}
	name := j.Env.Version + "-" + j.Env.Topology
	if j.Env.Config != "" {
		name = j.Env.Config + "-" + name
	}
	if j.Kind == kindCorpus {
		name = "corpus-" + name
	}

	return name + ".log"
}

// LocalPlan is what `local` runs.
type LocalPlan struct {
	Versions, Topologies []string
	Configs, Corpus      []Env
	Examples, Cross      bool
}

// Jobs lists the environments: the longest first, so that none is left running alone at
// the end, and clusters alternating with single servers, so that about half of the
// jobs run a cluster (three containers each): the corpus, the server configs, the
// matrix by release, then the examples and the cross-version test. Offsets of the ports
// start at 10, so that `up` (offset 0) runs beside it.
func (p LocalPlan) Jobs() []Job {
	var jobs []Job
	for _, e := range p.Corpus {
		jobs = append(jobs, Job{Kind: kindCorpus, Env: e})
	}
	for _, e := range p.Configs {
		jobs = append(jobs, Job{Kind: kindMatrix, Env: e})
	}
	for _, v := range p.Versions {
		for _, t := range p.Topologies {
			jobs = append(jobs, Job{Kind: kindMatrix, Env: Env{Version: v, Topology: t}})
		}
	}
	if p.Examples {
		jobs = append(jobs, Job{Kind: kindExamples})
	}
	if p.Cross {
		jobs = append(jobs, Job{Kind: kindCross, Versions: prVersions})
	}
	for i := range jobs {
		e := &jobs[i].Env
		e.Offset = (i + 1) * 10
		e.Suffix = strings.NewReplacer(".", "", "-", "").Replace(jobs[i].Kind + e.Config + e.Version)
	}

	return jobs
}

// Local runs the jobs, at most jobs at a time, each with its log in .ci-local/; prints a
// line per finished job and the end of the log of a failed one. bin is the modhouse
// binary of the e2e tests.
func (r *Runner) Local(ctx context.Context, p LocalPlan, jobs int, bin, codec string) error {
	dir := filepath.Join(r.Root, ".ci-local")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	var (
		mu     sync.Mutex
		failed []string
		wg     sync.WaitGroup
		sem    = make(chan struct{}, max(jobs, 1))
	)
	for _, j := range p.Jobs() {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			start := time.Now()
			path := filepath.Join(dir, j.log())
			err := r.localJob(ctx, j, path, bin, codec)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				r.Logf("=== ok   %s (%ds)", j.Name(), int(time.Since(start).Seconds()))

				return
			}
			failed = append(failed, j.Name())
			r.Logf("=== FAIL %s (%s)", j.Name(), path)
			r.Logf("%s", tail(path, 40))
		})
	}
	wg.Wait()
	if len(failed) > 0 {
		return fmt.Errorf("%w: %d environment(s): %s", errFailed, len(failed), strings.Join(failed, "; "))
	}
	r.Logf("=== ci-local: all green")

	return nil
}

func (r *Runner) localJob(ctx context.Context, j Job, path, bin, codec string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	jr := &Runner{Root: r.Root, Out: f}
	var runErr error
	switch j.Kind {
	case kindExamples:
		runErr = jr.Examples(ctx, bin, examplesVersion, j.Env.Offset, j.Env.Suffix, baseRef())
	case kindCross:
		runErr = jr.Cross(ctx, j.Versions, j.Env.Offset, j.Env.Suffix)
	case kindCorpus:
		runErr = jr.RunEnv(ctx, j.Env, []string{SuiteCorpus}, Tests{Bin: bin, Race: true})
	default:
		e := j.Env
		if e.Config == configOdd {
			e.Codec = codec
		}
		runErr = jr.RunEnv(ctx, e, defaultSuites(e), Tests{Bin: bin, Race: true})
	}
	if runErr != nil {
		jr.Logf("FAILED: %v", runErr)
	}

	return runErr
}

// baseRef is the base of check consistency of examples/shop.
func baseRef() string {
	if ref := os.Getenv("MODHOUSE_EXAMPLES_BASE_REF"); ref != "" {
		return ref
	}

	return "HEAD"
}

// tail returns the last n lines of a file.
func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := bytes.Split(bytes.TrimRight(b, "\n"), []byte("\n"))

	return string(bytes.Join(lines[max(len(lines)-n, 0):], []byte("\n")))
}

// Matrix are the environments of the workflows of a set (pr, nightly), as the JSON the
// strategy.matrix of a GitHub job takes (fromJSON).
type Matrix struct {
	Integration  MatrixList `json:"integration"`
	Corpus       MatrixList `json:"corpus"`
	ServerConfig MatrixList `json:"server_config"`
	Cross        MatrixList `json:"cross"`
}

// MatrixList is a strategy.matrix with explicit entries.
type MatrixList struct {
	Include []MatrixEntry `json:"include"`
}

// MatrixEntry is one job of a matrix: its name and the arguments of `go run ./internal/ci`.
type MatrixEntry struct {
	Name     string `json:"name"`
	Args     string `json:"args"`
	Optional bool   `json:"optional"`
}

// WorkflowMatrix returns the matrix of a set: pr or nightly.
func WorkflowMatrix(set string) (Matrix, error) {
	var versions []string
	var cross [][]string
	var configs []Env
	switch set {
	case "pr":
		versions, cross, configs = prVersions, [][]string{prVersions}, serverConfigs
	case "nightly":
		versions, cross = nightlyVersions, nightlyCross
	default:
		return Matrix{}, fmt.Errorf("%w: unknown set %q (want pr or nightly)", errUsage, set)
	}
	var m Matrix
	for _, v := range versions {
		for _, t := range topologies {
			e := Env{Version: v, Topology: t}
			args := fmt.Sprintf("--version %s --topology %s", v, t)
			m.Integration.Include = append(m.Integration.Include, MatrixEntry{
				Name: e.Version + ", " + e.Topology, Args: "env " + args, Optional: optional(v),
			})
			m.Corpus.Include = append(m.Corpus.Include, MatrixEntry{
				Name: e.Version + ", " + e.Topology, Args: "env --suites corpus " + args, Optional: optional(v),
			})
		}
	}
	for _, e := range configs {
		m.ServerConfig.Include = append(m.ServerConfig.Include, MatrixEntry{
			Name: e.Version + ", " + e.Topology + ", server config " + e.Config,
			Args: fmt.Sprintf("env --version %s --topology %s --config %s", e.Version, e.Topology, e.Config),
		})
	}
	for _, vs := range cross {
		opt := false
		for _, v := range vs {
			opt = opt || optional(v)
		}
		m.Cross.Include = append(m.Cross.Include, MatrixEntry{
			Name: strings.Join(vs, " "), Args: "cross --versions '" + strings.Join(vs, " ") + "'", Optional: opt,
		})
	}

	return m, nil
}
