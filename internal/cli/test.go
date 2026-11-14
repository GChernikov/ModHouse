package cli

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/gitref"
	"github.com/gchernikov/modhouse/internal/modtest"
)

func (a *app) testCommand() *cobra.Command {
	var (
		sel         selection
		noScenarios bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Run smoke, contracts, scenarios and layer dependency checks against the installed modules",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			c, err := a.config()
			if err != nil {
				return err
			}
			fsys, err := modulesFS(c)
			if err != nil {
				return err
			}
			h, err := httpInterface(c)
			if err != nil {
				return err
			}
			db, err := c.Connection.Open(cmd.Context(), "")
			if err != nil {
				return err
			}
			defer db.Close()
			s := &modtest.Suite{
				DB: db, FS: fsys, Options: a.engineOptions(c), Modules: sel.modules, SkipTags: sel.skipTags,
				NoScenarios: noScenarios, TestEnvironment: c.TestEnvironment, Timeout: timeout, HTTP: h,
			}
			rep, err := s.Execute(cmd.Context())
			if rep != nil {
				if oerr := a.output(cmd, rep, func(w io.Writer) { printTests(w, rep) }); oerr != nil {
					return oerr
				}
			}
			if err != nil {
				return err
			}
			if !rep.OK() {
				return findings(errTests)
			}

			return nil
		},
	}
	sel.add(cmd, true)
	cmd.Flags().BoolVar(&noScenarios, "no-scenarios", false,
		"run only the read-only checks (smoke, contracts, layer dependencies); safe on any database")
	cmd.Flags().DurationVar(&timeout, "timeout", modtest.DefaultTimeout, "time limit per module")

	return cmd
}

// httpInterface returns the HTTP interface of the connection for expected_json_file
// checks (nil without connection.http_url).
func httpInterface(c *config.Config) (*modtest.HTTP, error) {
	conn := c.Connection
	if conn.HTTPURL == "" {
		return nil, nil //nolint:nilnil // no interface configured
	}
	auth, err := conn.Auth()
	if err != nil {
		return nil, err
	}

	return &modtest.HTTP{URL: conn.HTTPURL, User: auth.Username, Password: auth.Password, Database: auth.Database},
		nil
}

// checkEnv holds what modhouse check and check consistency share: the config, the
// modules of HEAD and of the base revision, the scratch databases.
type checkEnv struct {
	cfg         *config.Config
	base, head  fs.FS
	newDatabase engine.NewDatabase
}

// openCheckEnv loads the config, opens the admin connection for scratch databases
// (test_environment only), which the returned function closes, and reads the modules of
// HEAD and baseRef.
func (a *app) openCheckEnv(ctx context.Context, baseRef string) (*checkEnv, func() error, error) {
	c, err := a.config()
	if err != nil {
		return nil, nil, err
	}
	newDB, closeAdmin, err := c.ScratchDatabases(ctx, a.logger)
	if err != nil {
		return nil, nil, err
	}
	head, err := modulesFS(c)
	if err != nil {
		return nil, nil, errors.Join(err, closeAdmin())
	}
	base, err := gitref.FS(ctx, c.ModulesPath(), baseRef)
	if err != nil {
		return nil, nil, errors.Join(err, closeAdmin())
	}

	return &checkEnv{cfg: c, base: base, head: head, newDatabase: newDB}, closeAdmin, nil
}

func (a *app) checkCommand() *cobra.Command {
	var (
		sel     selection
		baseRef string
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use: "check --base-ref REF",
		Short: "The checks of a project's CI in one run: validate, install into a scratch database, test, " +
			"check consistency",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			env, closeAdmin, err := a.openCheckEnv(cmd.Context(), baseRef)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, closeAdmin()) }()
			h, err := httpInterface(env.cfg)
			if err != nil {
				return err
			}
			p := &check.Project{
				Base: env.base, Head: env.head, Options: a.engineOptions(env.cfg), Modules: sel.modules,
				SkipTags: sel.skipTags, NewDatabase: env.newDatabase, HTTP: h, Timeout: timeout,
			}
			rep, err := p.Check(cmd.Context())
			if rep != nil {
				if oerr := a.output(cmd, rep, func(w io.Writer) { printProject(w, rep) }); oerr != nil {
					return oerr
				}
			}
			switch {
			case err != nil:
				return err
			case rep.Worst() == check.StatusError:
				return errCheck // not a finding: ExitCodeError
			case rep.Worst() == check.StatusFailed:
				return findings(errCheck)
			}

			return nil
		},
	}
	sel.add(cmd, true)
	cmd.Flags().StringVar(&baseRef, "base-ref", "", "git ref of the base revision, e.g. origin/main (required)")
	cmd.Flags().DurationVar(&timeout, "timeout", modtest.DefaultTimeout, "time limit of the tests per module")
	_ = cmd.MarkFlagRequired("base-ref")
	cmd.AddCommand(a.consistencyCommand())

	return cmd
}

func (a *app) consistencyCommand() *cobra.Command {
	var (
		sel      selection
		baseRef  string
		isolated bool
		parallel int
	)
	cmd := &cobra.Command{
		Use:   "consistency --base-ref REF",
		Short: "Check schema(REF) + migrations(HEAD) == schema(HEAD) and schema.lock, per module",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			env, closeAdmin, err := a.openCheckEnv(cmd.Context(), baseRef)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, closeAdmin()) }()
			cons := &check.Consistency{
				Base: env.base, Head: env.head, Options: a.engineOptions(env.cfg), Modules: sel.modules,
				SkipTags: sel.skipTags, Isolated: isolated, Parallel: parallel, NewDatabase: env.newDatabase,
			}
			rep, err := cons.Check(cmd.Context())
			if err != nil {
				return err
			}
			if err := a.output(cmd, rep, func(w io.Writer) { printConsistency(w, rep) }); err != nil {
				return err
			}
			if !rep.OK() {
				return findings(errConsistent)
			}

			return nil
		},
	}
	sel.add(cmd, true)
	cmd.Flags().StringVar(&baseRef, "base-ref", "", "git ref to compare with, e.g. origin/main (required)")
	cmd.Flags().BoolVar(&isolated, "isolated", false, "check every module in its own scratch databases "+
		"with only its dependencies (slower; catches a dependency on a module not in depends_on)")
	cmd.Flags().IntVar(&parallel, "parallel", check.DefaultParallel,
		"modules checked at the same time with --isolated")
	_ = cmd.MarkFlagRequired("base-ref")

	return cmd
}
