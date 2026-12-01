package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
		update      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Run smoke, contracts, scenarios and layer dependency checks against the installed modules",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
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
				Update: update, Write: projectWriter(c),
			}
			rep, err := s.Execute(cmd.Context())
			if rep != nil {
				a.output(rep, func(w io.Writer) { printTests(w, rep) })
			}
			if err != nil {
				return err
			}
			if !rep.OK() {
				return check.ErrTestsFailed
			}

			return nil
		},
	}
	sel.add(cmd, true)
	cmd.Flags().BoolVar(&noScenarios, "no-scenarios", false,
		"run only the read-only checks (smoke, contracts, layer dependencies); safe on any database")
	cmd.Flags().BoolVar(&update, "update", false,
		"write the result of each query of expect/ into its .csv (each run twice, an unstable result refused)")
	cmd.Flags().DurationVar(&timeout, "timeout", modtest.DefaultTimeout, "time limit per module")

	return cmd
}

// projectWriter writes a file of the modules by its path under modules_dir (the results
// of --update).
func projectWriter(c *config.Config) func(string, []byte) error {
	return func(p string, data []byte) error {
		root, err := os.OpenRoot(c.ModulesPath())
		if err != nil {
			return err
		}
		defer root.Close()

		return root.WriteFile(filepath.FromSlash(p), data, 0o644)
	}
}

// httpInterface returns the HTTP interface of the connection for the scenarios (nil
// without connection.http_url).
func httpInterface(c *config.Config) (*modtest.HTTP, error) {
	conn := c.Connection
	if conn.HTTPURL == "" {
		return nil, nil //nolint:nilnil // no interface configured
	}
	auth, err := conn.Auth()
	if err != nil {
		return nil, err
	}

	return &modtest.HTTP{URL: conn.HTTPURL, User: auth.Username, Password: auth.Password}, nil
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
	ref, err := requireBaseRef(baseRef, c)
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
	base, err := gitref.FS(ctx, c.ModulesPath(), ref)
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
		Use: "check [--base-ref REF]",
		Short: "The checks of a project's CI in one run: lint, install into a scratch database, test, " +
			"check consistency",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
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
				a.output(rep, func(w io.Writer) { printProject(w, rep) })
			}

			return err // of the step that did not pass
		},
	}
	sel.add(cmd, true)
	cmd.Flags().StringVar(&baseRef, "base-ref", "",
		"git ref of the base revision, e.g. origin/main (default: base_ref of the config)")
	cmd.Flags().DurationVar(&timeout, "timeout", modtest.DefaultTimeout, "time limit of the tests per module")
	cmd.AddCommand(a.consistencyCommand())

	return cmd
}

func (a *app) consistencyCommand() *cobra.Command {
	var (
		sel      selection
		baseRef  string
		isolated bool
		parallel int
		update   bool
	)
	cmd := &cobra.Command{
		Use:   "consistency [--base-ref REF]",
		Short: "Check schema(REF) + migrations(HEAD) == schema(HEAD) and schema.lock, per module",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			env, closeAdmin, err := a.openCheckEnv(cmd.Context(), baseRef)
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, closeAdmin()) }()
			h, err := httpInterface(env.cfg)
			if err != nil {
				return err
			}
			cons := &check.Consistency{
				Base: env.base, Head: env.head, Options: a.engineOptions(env.cfg), Modules: sel.modules,
				SkipTags: sel.skipTags, Isolated: isolated, Parallel: parallel, NewDatabase: env.newDatabase,
				HTTP: h, Update: update, Write: projectWriter(env.cfg),
			}
			rep, err := cons.Check(cmd.Context())
			if err != nil {
				return err
			}
			a.output(rep, func(w io.Writer) { printConsistency(w, rep) })

			return rep.Err()
		},
	}
	sel.add(cmd, true)
	cmd.Flags().StringVar(&baseRef, "base-ref", "",
		"git ref to compare with, e.g. origin/main (default: base_ref of the config)")
	cmd.Flags().BoolVar(&isolated, "isolated", false, "check every module in its own scratch databases "+
		"with only its dependencies (slower; catches a dependency on a module not in depends_on)")
	cmd.Flags().IntVar(&parallel, "parallel", check.DefaultParallel,
		"modules checked at the same time with --isolated")
	cmd.Flags().BoolVar(&update, "update", false, "write the result of each query of the tests of migrations "+
		"into its .csv (each run twice, an unstable result refused)")

	return cmd
}

// baseRefOf is the git ref of the base revision: the flag, else base_ref of the config
// (MODHOUSE_BASE_REF over the file); "" when neither names one.
func baseRefOf(flag string, c *config.Config) string {
	if flag != "" {
		return flag
	}

	return c.BaseRef
}

// requireBaseRef is baseRefOf for a command that cannot run without a base.
func requireBaseRef(flag string, c *config.Config) (string, error) {
	if ref := baseRefOf(flag, c); ref != "" {
		return ref, nil
	}

	return "", fmt.Errorf("%w: no base revision: pass --base-ref, or set base_ref in modhouse.yaml "+
		"(MODHOUSE_BASE_REF)", errUsage)
}
