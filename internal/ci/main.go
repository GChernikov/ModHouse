// Command ci runs the environments of modhouse's own CI (docs/DESIGN.md, "Check zones",
// zone 1; CONTRIBUTING.md, "CI"): ClickHouse in Docker of a release and topology, the
// suites of go test against it, the matrix of releases. It is not part of the modhouse
// binary and is not needed by a project: `go run ./internal/ci <command>`, or the
// targets of the Makefile.
//
//	up | down     [env flags]                    an environment for development
//	test -suite S [env flags]                    a suite against an environment that is up
//	env           [env flags] [-suites S,...]    up, the suites, down (a job of the matrix)
//	examples      [-version V] [-base-ref REF]   modhouse check and the e2e test of examples/shop
//	cross         [-versions 'V ...']            schema.lock across releases
//	local         [-group G] [-jobs N] [flags]   a group: commit (default) or full
//	matrix        -group commit|full             the matrix of a workflow, as JSON
//	cover         [-version V]                   coverage of every test into coverage.out
//	deadcode                                     fails on a function nothing calls, not even a test
//	fuzz                                         every fuzz test for a while (part of the group full)
//	site          [-serve]                       the documentation site into .site/ (uvx, Zensical)
//
// Env flags: -version (default 26.8), -topology single|cluster (default single),
// -config odd|eager, -offset N (host ports shifted by N), -suffix S (compose project).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The errors of the command; a failed command or test is errFailed.
var (
	errUsage  = errors.New("usage")
	errFailed = errors.New("failed")
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ci:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%w: go run ./internal/ci "+
			"<up|down|test|env|examples|cross|local|matrix|cover|deadcode|fuzz|site> [flags]", errUsage)
	}
	root, err := repoRoot()
	if err != nil {
		return err
	}
	r := &Runner{Root: root, Out: os.Stdout}
	cmd, args := args[0], args[1:]
	if f, ok := plainCommands[cmd]; ok {
		return f(r, ctx)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	if f, ok := flagCommands[cmd]; ok {
		return f(ctx, r, fs, args)
	}
	switch cmd {
	case "up", "down", "test", "env":
		e := envFlags(fs)
		suite := fs.String("suite", "", "test: the suite ("+strings.Join(suites, ", ")+")")
		list := fs.String("suites", "", "env: the suites (default: integration, fault, e2e)")
		race := fs.Bool("race", true, "run the integration suite with -race")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if err := e.check(); err != nil {
			return err
		}
		if e.Config == configOdd {
			e.Codec = oddCodec()
		}

		return envCommand(ctx, r, cmd, *e, *suite, *list, *race)
	case "examples":
		version := fs.String("version", examplesVersion, "the release of ClickHouse")
		base := fs.String("base-ref", baseRef(), "the base of check consistency")
		if err := fs.Parse(args); err != nil {
			return err
		}
		bin, err := r.binary(ctx)
		if err != nil {
			return err
		}

		return r.Examples(ctx, bin, *version, 0, "", *base)
	case "cross":
		versions := fs.String("versions", strings.Join(prVersions, " "), "the releases, separated by spaces")
		offset := fs.Int("offset", 0, "shift of the host ports")
		if err := fs.Parse(args); err != nil {
			return err
		}

		return r.Cross(ctx, strings.Fields(*versions), *offset, "")
	case "matrix":
		group := fs.String("group", groupCommit, "commit or full")
		if err := fs.Parse(args); err != nil {
			return err
		}
		m, err := WorkflowMatrix(*group)
		if err != nil {
			return err
		}

		return json.NewEncoder(r.Out).Encode(m)
	case "cover":
		version := fs.String("version", examplesVersion, "the release of ClickHouse")
		if err := fs.Parse(args); err != nil {
			return err
		}

		return r.Cover(ctx, *version)
	default:
		return fmt.Errorf("%w: unknown command %q", errUsage, cmd)
	}
}

// flagCommands are the commands that parse their flags themselves.
var flagCommands = map[string]func(context.Context, *Runner, *flag.FlagSet, []string) error{
	"local": localCommand,
	"site":  siteCommand,
}

// siteCommand builds the documentation site, or serves it with -serve.
func siteCommand(ctx context.Context, r *Runner, fs *flag.FlagSet, args []string) error {
	serve := fs.Bool("serve", false, "serve the site on localhost:8000 instead of building it")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return r.Site(ctx, *serve)
}

// plainCommands are the commands without flags.
var plainCommands = map[string]func(*Runner, context.Context) error{
	"deadcode": (*Runner).Deadcode,
	"fuzz":     (*Runner).Fuzz,
}

func envFlags(fs *flag.FlagSet) *Env {
	e := &Env{}
	fs.StringVar(&e.Version, "version", examplesVersion, "the release of ClickHouse (a tag of the image, or head)")
	fs.StringVar(&e.Topology, "topology", topoSingle, "single, cluster or replicated")
	fs.StringVar(&e.Config, "config", "", "a server configuration of docker/: odd or eager")
	fs.IntVar(&e.Offset, "offset", 0, "shift of the host ports")
	fs.StringVar(&e.Suffix, "suffix", "", "suffix of the compose project")

	return e
}

func (e Env) check() error {
	if e.Topology != topoSingle && e.Topology != topoCluster && e.Topology != topoReplicated {
		return fmt.Errorf("%w: topology %q: want single, cluster or replicated", errUsage, e.Topology)
	}
	if e.Config != "" && e.Config != configOdd && e.Config != configEager {
		return fmt.Errorf("%w: config %q: want odd or eager", errUsage, e.Config)
	}

	return nil
}

func envCommand(ctx context.Context, r *Runner, cmd string, e Env, suite, list string, race bool) error {
	switch cmd {
	case "up":
		return e.Up(ctx, r)
	case "down":
		return e.Down(ctx, r)
	}
	run := defaultSuites(e)
	if cmd == "test" {
		list = suite
		if list == "" {
			return fmt.Errorf("%w: test: -suite is required", errUsage)
		}
	}
	if list != "" {
		var err error
		if run, err = parseSuites(list); err != nil {
			return err
		}
	}
	t := Tests{Race: race}
	if slices.Contains(run, SuiteE2E) || slices.Contains(run, SuiteFault) {
		var err error
		if t.Bin, err = r.binary(ctx); err != nil {
			return err
		}
	}
	if cmd == "env" {
		return r.RunEnv(ctx, e, run, t)
	}
	var errs []error
	for _, s := range run {
		errs = append(errs, r.RunSuite(ctx, e, s, t))
	}

	return errors.Join(errs...)
}

// localCommand runs a group on this machine. Every flag also has a variable of the
// environment (as the Makefile passes them): CI_GROUP, CI_JOBS, CI_VERSIONS, CI_TOPOLOGIES,
// CI_CONFIGS (config:version:topology), CI_CORPUS (version:topology), CI_EXAMPLES,
// CI_CROSS (0 skips). A variable or flag narrows the group; an empty list skips that part.
func localCommand(ctx context.Context, r *Runner, fs *flag.FlagSet, args []string) error {
	name := fs.String("group", envOr("CI_GROUP", groupCommit), "commit or full")
	jobs := fs.Int("jobs", envInt("CI_JOBS", 8), "environments at a time")
	fs.String("versions", "", "releases of the matrix (default: of the group)")
	fs.String("topologies", "", "topologies of the matrix (default: of the group)")
	fs.String("configs", "", "server configs as config:version:topology; empty skips them")
	fs.String("corpus", "", "corpus environments as version:topology; empty skips them")
	examples := fs.Bool("examples", os.Getenv("CI_EXAMPLES") != "0", "run examples/shop, if in the group")
	cross := fs.Bool("cross", os.Getenv("CI_CROSS") != "0", "run the cross-version test, if in the group")
	if err := fs.Parse(args); err != nil {
		return err
	}
	g, err := GroupByName(*name)
	if err != nil {
		return err
	}
	p := LocalPlan{
		Matrix: narrowMatrix(g.Matrix,
			setting(fs, "versions", "CI_VERSIONS"), setting(fs, "topologies", "CI_TOPOLOGIES")),
		Configs: g.Configs, Corpus: g.Corpus, Examples: g.Examples && *examples, Cross: g.Cross && *cross,
		Fuzz: g.Fuzz,
	}
	if s := setting(fs, "configs", "CI_CONFIGS"); s != nil {
		if p.Configs, err = parseEnvs(*s, true); err != nil {
			return err
		}
	}
	if s := setting(fs, "corpus", "CI_CORPUS"); s != nil {
		if p.Corpus, err = parseEnvs(*s, false); err != nil {
			return err
		}
	}
	bin, err := r.binary(ctx)
	if err != nil {
		return err
	}

	return r.Local(ctx, p, *jobs, bin, oddCodec())
}

// setting is the value of a flag given on the command line, else of the variable of the
// environment; nil when neither is set.
func setting(fs *flag.FlagSet, name, env string) *string {
	var out *string
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			v := f.Value.String()
			out = &v
		}
	})
	if out == nil {
		if v, ok := os.LookupEnv(env); ok {
			out = &v
		}
	}

	return out
}

// narrowMatrix replaces the matrix of a group by releases × topologies when either is
// given; the one not given comes from the group.
func narrowMatrix(matrix []Env, versions, topos *string) []Env {
	if versions == nil && topos == nil {
		return matrix
	}
	var vs, ts []string
	for _, e := range matrix {
		if !slices.Contains(vs, e.Version) {
			vs = append(vs, e.Version)
		}
		if !slices.Contains(ts, e.Topology) {
			ts = append(ts, e.Topology)
		}
	}
	if versions != nil {
		vs = strings.Fields(*versions)
	}
	if topos != nil {
		ts = strings.Fields(*topos)
	}

	return crossEnvs(vs, ts)
}

// parseEnvs reads environments written as config:version:topology (config) or
// version:topology, separated by spaces.
func parseEnvs(s string, config bool) ([]Env, error) {
	var out []Env
	for f := range strings.FieldsSeq(s) {
		parts := strings.Split(f, ":")
		var e Env
		switch {
		case config && len(parts) == 3:
			e = Env{Config: parts[0], Version: parts[1], Topology: parts[2]}
		case !config && len(parts) == 2:
			e = Env{Version: parts[0], Topology: parts[1]}
		default:
			return nil, fmt.Errorf("%w: environment %q: want [config:]version:topology", errUsage, f)
		}
		if err := e.check(); err != nil {
			return nil, err
		}
		out = append(out, e)
	}

	return out, nil
}

// oddCodecs are the default compression codecs of the odd configuration; ODD_CODEC
// picks one, else ODD_SEED (default: the time), printed by `up` to repeat a run.
var oddCodecs = []string{"ZSTD(1)", "LZ4HC(9)", "ZSTD(3)", "LZ4"}

func oddCodec() string {
	if c := os.Getenv("ODD_CODEC"); c != "" {
		return c
	}
	seed := envInt("ODD_SEED", int(time.Now().Unix()))

	return oddCodecs[seed%len(oddCodecs)]
}

// binary builds the modhouse binary of the e2e tests into bin/modhouse, unless
// MODHOUSE_BIN names one.
func (r *Runner) binary(ctx context.Context) (string, error) {
	if bin := os.Getenv("MODHOUSE_BIN"); bin != "" {
		return filepath.Abs(bin)
	}
	bin := filepath.Join(r.Root, "bin", "modhouse")

	return bin, r.Build(ctx, bin, false)
}

// repoRoot is the directory of go.mod above the working directory.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("%w: go.mod not found above the working directory", errUsage)
		}
		dir = parent
	}
}

func envOr(name, def string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}

	return def
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}

	return def
}
