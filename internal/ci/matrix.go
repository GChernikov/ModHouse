package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The matrix of the library CI (CONTRIBUTING.md, "Releases"; docs/DESIGN.md, "Support"):
// the one place that lists the releases and the groups, read by the workflows (`matrix`)
// and by `local`.
var (
	// prVersions are the main releases, every one in the group full: production of the
	// first user (25.5), the LTS releases and the latest stable.
	prVersions = []string{"25.5", "26.3", "26.8", "26.10"}
	// nightlyVersions are added to the group full every night: the other releases still
	// supported, the stable release newer than the latest of prVersions, and head as an
	// early warning (its failures do not fail the run).
	nightlyVersions = []string{"25.8", "26.9", "26.11", "head"}
	topologies      = []string{topoCluster, topoSingle}
	// serverConfigs: the suite on servers whose settings and default profile differ from
	// the defaults (docker/odd, docker/eager).
	serverConfigs = []Env{
		{Config: configOdd, Version: "25.5", Topology: topoCluster},
		{Config: configEager, Version: "26.10", Topology: topoSingle},
	}
	// localCorpus is the corpus of the group full on this machine: two releases, both
	// topologies (the nightly workflow runs it on every release).
	localCorpus = []Env{
		{Version: "26.3", Topology: topoCluster},
		{Version: "26.3", Topology: topoSingle},
		{Version: "26.10", Topology: topoCluster},
		{Version: "26.10", Topology: topoSingle},
	}
	// replicatedEnvs are the environments of the replicated topology (a database with
	// engine Replicated on two shards of two replicas): the LTS the corpus schema written
	// for it installs on (GitLab: 26.8+ refuses it), the latest stable, and the oldest
	// supported release, whose Keeper lacks the flag a refreshable view needs.
	replicatedEnvs = []Env{
		{Version: "26.3", Topology: topoReplicated},
		{Version: "26.10", Topology: topoReplicated},
		{Version: "25.5", Topology: topoReplicated},
	}
	// nightlyCross are the sets of releases of the nightly cross-version test; a set with
	// head is optional, so the newest stable release has a set of its own.
	nightlyCross = [][]string{{"25.5", "25.8", "26.9"}, {"25.5", "26.10", "26.11"}, {"25.5", "26.10", "head"}}
)

// shardedVersions run their plain cluster environment on two shards of two replicas
// (docker/shards) instead of one shard: Distributed tables, replicas: one and
// one_per_shard are checked where shards differ.
var shardedVersions = []string{"26.10"}

// raceEnv is the environment whose integration suite runs with -race: races are in the
// Go code and do not depend on the release, and a cluster takes the most concurrent paths.
var raceEnv = Env{Version: "26.10", Topology: topoCluster}

// The groups of the CI (docs/ROADMAP.md, C0).
const (
	groupCommit = "commit" // before a commit, on a pull request
	groupFull   = "full"   // at the end of a stage, before a release, nightly
)

// Group is a named set of environments.
type Group struct {
	Matrix, Configs, Corpus []Env
	Examples, Cross, Fuzz   bool
}

// GroupByName returns a group of the CI.
func GroupByName(name string) (Group, error) {
	switch name {
	case groupCommit:
		return Group{
			Matrix:  []Env{{Version: "25.5", Topology: topoSingle}, raceEnv, replicatedEnvs[1]},
			Configs: serverConfigs, Examples: true, Cross: true,
			// Both topologies: most schemas of the corpus are written for a single server
			// and are skipped on a cluster.
			Corpus: []Env{raceEnv, {Version: "26.10", Topology: topoSingle}},
		}, nil
	case groupFull:
		return Group{
			Matrix: slices.Concat(crossEnvs(prVersions, topologies), replicatedEnvs), Configs: serverConfigs,
			Corpus:   slices.Concat(localCorpus, replicatedEnvs[:1]),
			Examples: true, Cross: true, Fuzz: true,
		}, nil
	}

	return Group{}, fmt.Errorf("%w: unknown group %q (want %s or %s)", errUsage, name, groupCommit, groupFull)
}

// crossEnvs is every release on every topology.
func crossEnvs(versions, topos []string) []Env {
	out := make([]Env, 0, len(versions)*len(topos))
	for _, v := range versions {
		for _, t := range topos {
			out = append(out, Env{Version: v, Topology: t})
		}
	}

	return out
}

// optional reports whether a failure on the release does not fail the run (head).
func optional(version string) bool { return version == "head" }

// Kind of a job of `local`.
const (
	kindMatrix   = "matrix"
	kindCorpus   = "corpus"
	kindExamples = "examples"
	kindCross    = "cross"
	kindFuzz     = "fuzz"
)

// Job is one environment of `local`.
type Job struct {
	Kind     string
	Env      Env
	Versions []string // cross
	Race     bool     // the integration suite runs with -race
}

// Name describes the job for a person.
func (j Job) Name() string {
	switch j.Kind {
	case kindCorpus:
		return "corpus, " + j.Env.Name()
	case kindExamples:
		return "examples (shop, starter)"
	case kindCross:
		return "cross-version schema.lock"
	case kindFuzz:
		return "fuzz"
	default:
		return j.Env.Name()
	}
}

// log is the file name of the log of the job in .ci-local/.
func (j Job) log() string {
	switch j.Kind {
	case kindExamples:
		return "examples.log"
	case kindCross:
		return "cross-versions.log"
	case kindFuzz:
		return "fuzz.log"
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
	Matrix, Configs, Corpus []Env
	Examples, Cross, Fuzz   bool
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
	for _, e := range p.Matrix {
		jobs = append(jobs, Job{Kind: kindMatrix, Env: e})
	}
	if p.Examples {
		jobs = append(jobs, Job{Kind: kindExamples})
	}
	if p.Cross {
		jobs = append(jobs, Job{Kind: kindCross, Versions: prVersions})
	}
	if p.Fuzz {
		jobs = append(jobs, Job{Kind: kindFuzz})
	}
	for i := range jobs {
		e := &jobs[i].Env
		e.Offset = (i + 1) * 10
		e.Suffix = strings.NewReplacer(".", "", "-", "").Replace(jobs[i].Kind + e.Config + e.Version)
	}
	if i := raceJob(jobs); i >= 0 {
		jobs[i].Race = true
	}

	return jobs
}

// raceJob is the index of the job that runs with -race: raceEnv, or the first job of the
// matrix when a narrowed run lacks it; -1 without a job of the matrix.
func raceJob(jobs []Job) int {
	first := -1
	for i, j := range jobs {
		if j.Kind != kindMatrix {
			continue
		}
		if j.Env.Config == "" && j.Env.Version == raceEnv.Version && j.Env.Topology == raceEnv.Topology {
			return i
		}
		if first < 0 {
			first = i
		}
	}

	return first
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
	case kindFuzz:
		runErr = jr.Fuzz(ctx)
	case kindCorpus:
		runErr = jr.RunEnv(ctx, j.Env, []string{SuiteCorpus}, Tests{Bin: bin})
	default:
		e := j.Env
		if e.Config == configOdd {
			e.Codec = codec
		}
		runErr = jr.RunEnv(ctx, e, defaultSuites(e), Tests{Bin: bin, Race: j.Race})
	}
	if runErr != nil {
		jr.Logf("FAILED: %v", runErr)
	}

	return runErr
}

// headRef is the base of check when none is given: the last commit, so that check
// sees the uncommitted changes.
const headRef = "HEAD"

// baseRef is the base of check consistency of examples/shop.
func baseRef() string {
	if ref := os.Getenv("MODHOUSE_EXAMPLES_BASE_REF"); ref != "" {
		return ref
	}

	return headRef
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

// Matrix are the environments of a workflow, as the JSON the strategy.matrix of a GitHub
// job takes (fromJSON).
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

// WorkflowMatrix returns the matrix of a group: commit for a pull request, full for the
// nightly run, which adds the nightly releases and takes the corpus on every release.
func WorkflowMatrix(name string) (Matrix, error) {
	if name != groupCommit && name != groupFull {
		return Matrix{}, fmt.Errorf("%w: group %q has no workflow (want %s or %s)",
			errUsage, name, groupCommit, groupFull)
	}
	g, err := GroupByName(name)
	if err != nil {
		return Matrix{}, err
	}
	cross := [][]string{prVersions}
	if name == groupFull {
		all := slices.Concat(prVersions, nightlyVersions)
		g.Matrix = slices.Concat(crossEnvs(all, topologies), replicatedEnvs)
		g.Corpus = slices.Concat(crossEnvs(all, topologies), replicatedEnvs[:1])
		cross = slices.Concat(cross, nightlyCross)
	}
	var m Matrix
	for _, e := range g.Matrix {
		args := fmt.Sprintf("env --version %s --topology %s", e.Version, e.Topology)
		if e != raceEnv {
			args += " --race=false"
		}
		m.Integration.Include = append(m.Integration.Include, MatrixEntry{
			Name: e.Version + ", " + e.Topology, Args: args, Optional: optional(e.Version),
		})
	}
	for _, e := range g.Corpus {
		m.Corpus.Include = append(m.Corpus.Include, MatrixEntry{
			Name:     e.Version + ", " + e.Topology,
			Args:     fmt.Sprintf("env --suites corpus --version %s --topology %s", e.Version, e.Topology),
			Optional: optional(e.Version),
		})
	}
	for _, e := range g.Configs {
		m.ServerConfig.Include = append(m.ServerConfig.Include, MatrixEntry{
			Name: e.Version + ", " + e.Topology + ", server config " + e.Config,
			Args: fmt.Sprintf("env --version %s --topology %s --config %s --race=false",
				e.Version, e.Topology, e.Config),
		})
	}
	for _, vs := range cross {
		m.Cross.Include = append(m.Cross.Include, MatrixEntry{
			Name: strings.Join(vs, " "), Args: "cross --versions '" + strings.Join(vs, " ") + "'",
			Optional: slices.ContainsFunc(vs, optional),
		})
	}

	return m, nil
}
