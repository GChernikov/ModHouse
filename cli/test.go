package cli

import (
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/gitref"
	"github.com/gchernikov/modhouse/internal/testenv"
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
			s := &modhousetest.Suite{
				DB: db, FS: fsys, Options: a.engineOptions(), Modules: sel.modules, SkipTags: sel.skipTags,
				NoScenarios: noScenarios, TestEnvironment: c.TestEnvironment, Timeout: timeout,
			}
			if c.Connection.HTTPURL != "" {
				auth, err := c.Connection.Auth()
				if err != nil {
					return err
				}
				s.HTTP = &modhousetest.HTTP{
					URL: c.Connection.HTTPURL, User: auth.Username, Password: auth.Password, Database: auth.Database,
				}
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

func (a *app) checkCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "check", Short: "Checks that need scratch databases"}
	var (
		sel      selection
		baseRef  string
		isolated bool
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
			if !c.TestEnvironment {
				return testenv.ErrNotTestEnvironment
			}
			head, err := a.modulesFS()
			if err != nil {
				return err
			}
			base, err := gitref.FS(cmd.Context(), c.ModulesPath(), baseRef)
			if err != nil {
				return err
			}
			admin, err := c.Connection.Open(cmd.Context(), "")
			if err != nil {
				return err
			}
			defer admin.Close()
			cluster := ""
			if c.Topology.Mode == "cluster" {
				cluster = c.Topology.Cluster
			}
			cons := &modhousetest.Consistency{
				Base: base, Head: head, Options: a.engineOptions(), Modules: sel.modules, SkipTags: sel.skipTags,
				Isolated:    isolated,
				NewDatabase: modhousetest.ScratchDatabases(admin, cluster, c.Connection.Open),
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
	sel.add(consistency, true)
	consistency.Flags().StringVar(&baseRef, "base-ref", "", "git ref to compare with, e.g. origin/main (required)")
	consistency.Flags().BoolVar(&isolated, "isolated", false, "check every module in its own scratch databases "+
		"with only its dependencies (slower; catches a dependency on a module not in depends_on)")
	_ = consistency.MarkFlagRequired("base-ref")
	cmd.AddCommand(consistency)

	return cmd
}
