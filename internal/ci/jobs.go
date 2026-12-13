package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// examplesVersion is the release of examples/shop and the default of `up`: the current
// LTS (CONTRIBUTING.md, "Releases").
const examplesVersion = "26.8"

// Examples runs the project zone on the examples (docs/DESIGN.md, "Check zones"):
// examples/shop and examples/starter, each on the ClickHouse of its compose.yml, with
// `modhouse check` exactly as a project's CI runs it, then the e2e test of the example.
// base is the base ref of check (MODHOUSE_EXAMPLES_BASE_REF in CI), per example as
// exampleBase gives it.
func (r *Runner) Examples(ctx context.Context, bin, version string, offset int, suffix, base string) error {
	shopBase, err := r.exampleBase(ctx, "shop", base)
	if err != nil {
		return err
	}
	starterBase, err := r.exampleBase(ctx, "starter", base)
	if err != nil {
		return err
	}

	return errors.Join(r.shop(ctx, bin, version, offset, suffix, shopBase),
		r.starter(ctx, bin, version, offset, suffix, starterBase))
}

// exampleBase returns the base ref of check for examples/<name>: base, or HEAD when a
// migration of the example that base has is changed or removed (a rename is both). The
// history of an example is a set of templates with no installation behind it, rewritten
// while the example is improved: schema(base) + the migrations of HEAD is then no
// comparison, and the e2e test of the shop proves its history instead (rolled back and
// installed again, equal to a fresh install). A real project never edits an applied
// migration: install refuses it.
func (r *Runner) exampleBase(ctx context.Context, name, base string) (string, error) {
	if base == headRef {
		return base, nil
	}
	out, err := r.output(ctx, "git", "diff", "--name-only", "--no-renames", "--diff-filter=MD", base, "--",
		":(glob)examples/"+name+"/modules/*/migrations/**")
	if err != nil {
		return "", err
	}
	if out == "" {
		return base, nil
	}
	r.Logf("examples/%s: migrations of %s rewritten, check compares with HEAD; the history is proven by "+
		"the e2e test:\n  %s", name, base, strings.ReplaceAll(out, "\n", "\n  "))

	return headRef, nil
}

// exampleServer starts the ClickHouse of the compose.yml of examples/<name> on the ports
// given and returns the function that stops it (with its logs after a failure).
func (r *Runner) exampleServer(ctx context.Context, name, version string, port, httpPort int, suffix string,
) (func(failed bool) error, error) {
	project := "modhouse-" + name
	if suffix != "" {
		project += "-" + suffix
	}
	composeEnv := []string{
		"CH_VERSION=" + version, "CH_PORT=" + strconv.Itoa(port), "CH_HTTP_PORT=" + strconv.Itoa(httpPort),
	}
	compose := func(ctx context.Context, args ...string) error {
		return r.Run(ctx, composeEnv, "docker",
			append([]string{"compose", "-f", "examples/" + name + "/compose.yml", "-p", project}, args...)...)
	}
	stop := func(failed bool) error {
		bg := context.WithoutCancel(ctx)
		if failed {
			_ = compose(bg, "logs", "--tail", "200")
		}

		return compose(bg, "down", "-v")
	}
	if err := compose(ctx, "up", "-d", "--wait"); err != nil {
		return nil, errors.Join(err, stop(true))
	}
	if err := waitPing(ctx, httpPort); err != nil {
		return nil, errors.Join(err, stop(true))
	}

	return stop, nil
}

// starter runs examples/starter: `modhouse check` with the environment of its .env on
// the ports of this run, then its e2e test, which runs the walkthrough of its README, and
// the tutorials of docs/GET_STARTED.md, docs/guides/PORTABLE_SCHEMA.md and
// docs/guides/EXTERNAL_MIGRATOR.md on the same server.
func (r *Runner) starter(ctx context.Context, bin, version string, offset int, suffix, base string) (err error) {
	port, httpPort := 37000+offset, 36123+offset
	stop, err := r.exampleServer(ctx, "starter", version, port, httpPort, suffix)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stop(err != nil)) }()
	dsn := fmt.Sprintf("clickhouse://default:starter@localhost:%d/starter", port)
	httpURL := fmt.Sprintf("http://localhost:%d", httpPort)
	var errs []error
	check := &Runner{Root: filepath.Join(r.Root, "examples", "starter"), Out: r.Out}
	if err := check.Run(ctx, []string{
		"MODHOUSE_DSN=" + dsn, "CLICKHOUSE_HTTP_URL=" + httpURL, "MODHOUSE_TEST_ENVIRONMENT=true",
	}, bin, "check", "--base-ref", base); err != nil {
		errs = append(errs, err)
	}
	if err := r.Run(ctx, []string{
		"MODHOUSE_TEST_DSN=" + dsn, "MODHOUSE_TEST_TOPOLOGY=single", "MODHOUSE_TEST_HTTP_URL=" + httpURL,
		"MODHOUSE_BIN=" + bin,
	}, "go", "test", "-tags", "e2e", "-count=1", "-run",
		"TestExampleStarter|TestGetStarted|TestPortableSchemaGuide|TestExternalMigratorGuide",
		"./examples/"); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// shop runs examples/shop: `modhouse check` with its modhouse.yaml moved to the ports of
// this run, then its e2e test.
func (r *Runner) shop(ctx context.Context, bin, version string, offset int, suffix, base string) (err error) {
	port, httpPort := 39000+offset, 38123+offset
	stop, err := r.exampleServer(ctx, "shop", version, port, httpPort, suffix)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, stop(err != nil)) }()
	project := "modhouse-shop"
	if suffix != "" {
		project += "-" + suffix
	}
	shop := filepath.Join(r.Root, "examples", "shop")
	cfg, err := os.ReadFile(filepath.Join(shop, "modhouse.yaml"))
	if err != nil {
		return err
	}
	moved := strings.NewReplacer("localhost:19000", "localhost:"+strconv.Itoa(port),
		"localhost:18123", "localhost:"+strconv.Itoa(httpPort)).Replace(string(cfg))
	dir, err := os.MkdirTemp("", project)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "modhouse.yaml")
	if err := os.WriteFile(path, []byte(moved), 0o600); err != nil {
		return err
	}

	var errs []error
	check := &Runner{Root: shop, Out: r.Out}
	if err := check.Run(ctx, []string{"MODHOUSE_MODULES_DIR=modules"}, bin, "check", "--config", path,
		"--base-ref", base); err != nil {
		errs = append(errs, err)
	}
	if err := r.Run(ctx, []string{
		fmt.Sprintf("MODHOUSE_TEST_DSN=clickhouse://default:shop@localhost:%d/shop", port),
		"MODHOUSE_TEST_TOPOLOGY=cluster", "MODHOUSE_TEST_CLUSTER=shop", "MODHOUSE_EXAMPLES_HISTORY=1",
		"MODHOUSE_EXAMPLES_BASE_REF=" + base,
		fmt.Sprintf("MODHOUSE_TEST_HTTP_URL=http://localhost:%d", httpPort), "MODHOUSE_BIN=" + bin,
	}, "go", "test", "-tags", "e2e", "-count=1", "-run", "TestExampleShop",
		"./examples/"); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// Cross runs the cross-version test of schema.lock: a single server of each release,
// the lock written by schema refresh on each adopted on every other one.
func (r *Runner) Cross(ctx context.Context, versions []string, offset int, suffix string) (err error) {
	envs := make([]Env, len(versions))
	for i, v := range versions {
		envs[i] = Env{
			Version: v, Topology: topoSingle, Offset: offset + i,
			Suffix: strings.Trim("cross-"+strings.ReplaceAll(v, ".", "")+"-"+suffix, "-"),
		}
	}
	defer func() {
		for _, e := range envs {
			if err != nil {
				e.Logs(ctx, r)
			}
			err = errors.Join(err, e.Down(ctx, r))
		}
	}()
	errs := make(chan error, len(envs))
	for _, e := range envs {
		go func() { errs <- e.Up(ctx, r) }()
	}
	upErrs := make([]error, 0, len(envs))
	for range envs {
		upErrs = append(upErrs, <-errs)
	}
	if err := errors.Join(upErrs...); err != nil {
		return err
	}
	dsns := make([]string, len(envs))
	for i, e := range envs {
		dsns[i] = fmt.Sprintf("clickhouse://default:%s@localhost:%d/modhouse", password, e.Port())
	}

	return r.Run(ctx, []string{"MODHOUSE_TEST_CROSS_DSNS=" + strings.Join(dsns, " ")}, "go", "test",
		"-tags", "integration,cross", "-count=1", "-v", "-run", "TestCrossVersionLock", "./internal/engine")
}

// Cover measures the coverage of the unit, integration, fault and e2e tests (the
// binary built with -cover) of every package on both topologies of version, each in a
// compose project of its own; writes coverage.out and prints the total (per function:
// go tool cover -func coverage.out).
func (r *Runner) Cover(ctx context.Context, version string) error {
	dir := filepath.Join(r.Root, ".cover")
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	e2eDir := filepath.Join(dir, "e2e")
	if err := os.MkdirAll(e2eDir, 0o750); err != nil {
		return err
	}
	bin := filepath.Join(dir, "modhouse")
	if err := r.Build(ctx, bin, true); err != nil {
		return err
	}
	// Initialize the binary's shared coverage metadata before concurrent e2e processes.
	if err := r.Run(ctx, []string{"GOCOVERDIR=" + e2eDir}, bin, "version"); err != nil {
		return err
	}
	var errs []error
	for _, topology := range []string{topoSingle, topoCluster} {
		e := Env{Version: version, Topology: topology, Offset: 500, Suffix: "cover"}
		errs = append(errs, r.RunEnv(ctx, e, defaultSuites(e), Tests{Bin: bin, CoverDir: dir}))
	}
	e2e := filepath.Join(dir, "e2e.out")
	err := r.Run(ctx, nil, "go", "tool", "covdata", "textfmt", "-i="+e2eDir, "-o="+e2e)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if err := mergeProfiles(filepath.Join(r.Root, "coverage.out"), dir); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if err := os.RemoveAll(dir); err != nil {
		errs = append(errs, err)
	}
	if err := r.Run(ctx, nil, "sh", "-c", "go tool cover -func coverage.out | tail -1"); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// mergeProfiles writes the coverage profiles of dir (*.out) as one profile of mode set.
func mergeProfiles(out, dir string) error {
	profiles, err := filepath.Glob(filepath.Join(dir, "*.out"))
	if err != nil {
		return err
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	_, _ = w.WriteString("mode: set\n")
	for _, p := range profiles {
		in, err := os.Open(p)
		if err != nil {
			return errors.Join(err, f.Close())
		}
		s := bufio.NewScanner(in)
		s.Buffer(make([]byte, 1<<20), 1<<20)
		for s.Scan() {
			if !strings.HasPrefix(s.Text(), "mode:") {
				_, _ = w.WriteString(s.Text() + "\n")
			}
		}
		if err := errors.Join(s.Err(), in.Close()); err != nil {
			return errors.Join(err, f.Close())
		}
	}

	return errors.Join(w.Flush(), f.Close())
}
