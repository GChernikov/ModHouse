package cli

import (
	"context"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/gitref"
	"github.com/gchernikov/modhouse/modhousetest"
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
			fsys, err := a.modulesFS()
			if err != nil {
				return err
			}
			db, err := c.Connection.Open(cmd.Context(), "")
			if err != nil {
				return err
			}
			defer db.Close()
			h, err := a.http()
			if err != nil {
				return err
			}
			s := &modhousetest.Suite{
				DB: db, FS: fsys, Options: a.engineOptions(), Modules: sel.modules, SkipTags: sel.skipTags,
				NoScenarios: noScenarios, TestEnvironment: c.TestEnvironment, Timeout: timeout, HTTP: h,
			}
			rep, err := s.Execute(cmd.Context())
			if rep != nil {
				if oerr := a.output(rep, func(w io.Writer) { printTests(w, rep) }, "json"); oerr != nil {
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
	cmd.Flags().DurationVar(&timeout, "timeout", modhousetest.DefaultTimeout, "time limit per module")

	return cmd
}

// http returns the HTTP interface of the connection for expected_json_file checks (nil
// without connection.http_url).
func (a *app) http() (*modhousetest.HTTP, error) {
	c := a.cfg.Connection
	if c.HTTPURL == "" {
		return nil, nil //nolint:nilnil // no interface configured
	}
	auth, err := c.Auth()
	if err != nil {
		return nil, err
	}

	return &modhousetest.HTTP{URL: c.HTTPURL, User: auth.Username, Password: auth.Password, Database: auth.Database},
		nil
}

func (a *app) checkCommand() *cobra.Command {
	var (
		sel      selection
		baseRef  string
		isolated bool
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use: "check --base-ref REF",
		Short: "The checks of a project's CI in one run: validate, install into a scratch database, test, " +
			"check consistency",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.checkProject(cmd.Context(), sel, baseRef, timeout)
		},
	}
	sel.add(cmd, true)
	cmd.Flags().StringVar(&baseRef, "base-ref", "", "git ref of the base revision, e.g. origin/main (required)")
	cmd.Flags().DurationVar(&timeout, "timeout", modhousetest.DefaultTimeout, "time limit of the tests per module")
	_ = cmd.MarkFlagRequired("base-ref")
	var (
		csel     selection
		cbaseRef string
	)
	consistency := &cobra.Command{
		Use:   "consistency --base-ref REF",
		Short: "Check schema(REF) + migrations(HEAD) == schema(HEAD) and schema.lock, per module",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			c, err := a.config()
			if err != nil {
				return err
			}
			head, err := a.modulesFS()
			if err != nil {
				return err
			}
			base, err := gitref.FS(cmd.Context(), c.ModulesPath(), cbaseRef)
			if err != nil {
				return err
			}
			newDB, closeAdmin, err := c.ScratchDatabases(cmd.Context(), a.logger)
			if err != nil {
				return err
			}
			defer closeAdmin() //nolint:errcheck // the result is reported
			cons := &modhousetest.Consistency{
				Base: base, Head: head, Options: a.engineOptions(), Modules: csel.modules, SkipTags: csel.skipTags,
				Isolated: isolated, NewDatabase: newDB,
			}
			rep, err := cons.Check(cmd.Context())
			if err != nil {
				return err
			}
			if err := a.output(rep, func(w io.Writer) { printConsistency(w, rep) }, "json"); err != nil {
				return err
			}
			if !rep.OK() {
				return findings(errConsistent)
			}

			return nil
		},
	}
	csel.add(consistency, true)
	consistency.Flags().StringVar(&cbaseRef, "base-ref", "", "git ref to compare with, e.g. origin/main (required)")
	consistency.Flags().BoolVar(&isolated, "isolated", false, "check every module in its own scratch databases "+
		"with only its dependencies (slower; catches a dependency on a module not in depends_on)")
	_ = consistency.MarkFlagRequired("base-ref")
	cmd.AddCommand(consistency)

	return cmd
}

// checkProject runs modhouse check (modhousetest.Project).
func (a *app) checkProject(ctx context.Context, sel selection, baseRef string, timeout time.Duration) error {
	if err := a.checkFormat("json"); err != nil {
		return err
	}
	c, err := a.config()
	if err != nil {
		return err
	}
	newDB, closeAdmin, err := c.ScratchDatabases(ctx, a.logger)
	if err != nil {
		return err
	}
	defer closeAdmin() //nolint:errcheck // the result is reported
	head, err := a.modulesFS()
	if err != nil {
		return err
	}
	base, err := gitref.FS(ctx, c.ModulesPath(), baseRef)
	if err != nil {
		return err
	}
	h, err := a.http()
	if err != nil {
		return err
	}
	p := &modhousetest.Project{
		Base: base, Head: head, Options: a.engineOptions(), Modules: sel.modules, SkipTags: sel.skipTags,
		NewDatabase: newDB, HTTP: h, Timeout: timeout,
	}
	rep, err := p.Check(ctx)
	if rep != nil {
		if oerr := a.output(rep, func(w io.Writer) { printProject(w, rep) }, "json"); oerr != nil {
			return oerr
		}
	}
	switch {
	case err != nil:
		return err
	case rep.Worst() == modhousetest.StatusError:
		return &ExitError{Code: ExitCodeError, Err: errCheck}
	case rep.Worst() == modhousetest.StatusFailed:
		return findings(errCheck)
	}

	return nil
}
