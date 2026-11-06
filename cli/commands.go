package cli

import (
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/gitref"
)

func (a *app) validateCommand() *cobra.Command {
	var (
		sel     selection
		baseRef string
	)
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Run the static checks (no database)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), false)
			if err != nil {
				return err
			}
			defer done()
			opts := sel.options()
			if baseRef != "" {
				base, err := gitref.FS(cmd.Context(), a.cfg.ModulesPath(), baseRef)
				if err != nil {
					return err
				}
				opts = append(opts, modhouse.BaseFS(base))
			}
			rep, err := eng.Validate(cmd.Context(), opts...)
			if err != nil {
				return err
			}
			if err := a.output(rep, func(w io.Writer) {
				printViolations(w, rep.Violations)
				fprintf(w, "%d violation(s) in %d module(s)\n", len(rep.Violations), len(rep.Modules))
			}, "json"); err != nil {
				return err
			}
			if !rep.OK() {
				return findings(fmt.Errorf("%w: %d violation(s)", errValidation, len(rep.Violations)))
			}

			return nil
		},
	}
	sel.add(cmd, false)
	cmd.Flags().StringVar(&baseRef, "base-ref", "", "also check migration_order against this git ref")

	return cmd
}

func (a *app) planCommand() *cobra.Command {
	var (
		sel            selection
		adopt, explain bool
	)
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Show what install (or adopt) would do; read-only",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			plan := eng.Plan
			if adopt {
				plan = eng.PlanAdopt
			}
			p, err := plan(cmd.Context(), appendIf(sel.options(), explain, modhouse.Explain())...)

			return a.planResult(p, err, false)
		},
	}
	sel.add(cmd, true)
	cmd.Flags().BoolVar(&adopt, "adopt", false, "plan adopt instead of install")
	cmd.Flags().BoolVar(&explain, "explain", false,
		"explain the objects of bootstrapped modules: order class and why, references (from schema.lock)")

	return cmd
}

// planResult prints a plan, also when it comes with findings, and returns err.
func (a *app) planResult(p *modhouse.Plan, err error, sql bool) error {
	if p != nil {
		if oerr := a.output(p, func(w io.Writer) { printPlan(w, p, sql) }, "json"); oerr != nil {
			return oerr
		}
	}

	return err
}

func (a *app) installCommand() *cobra.Command {
	var (
		sel                                  selection
		dryRun, noVerify, outOfOrder, noLock bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install modules and apply pending migrations and repeatables",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			opts := sel.options()
			opts = appendIf(opts, dryRun, modhouse.DryRun())
			opts = appendIf(opts, noVerify, modhouse.NoVerify())
			opts = appendIf(opts, outOfOrder, modhouse.AllowOutOfOrder())
			opts = appendIf(opts, noLock, modhouse.NoLock())
			p, err := eng.Install(cmd.Context(), opts...)

			return a.planResult(p, err, dryRun)
		},
	}
	sel.add(cmd, true)
	f := cmd.Flags()
	f.BoolVar(&dryRun, "dry-run", false, "print the statements that would run; execute and record nothing")
	f.BoolVar(&noVerify, "no-verify", false, "skip the verification after applying")
	f.BoolVar(&outOfOrder, "allow-out-of-order", false,
		"apply pending migrations older than the latest applied one (development databases)")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")

	return cmd
}

func (a *app) adoptCommand() *cobra.Command {
	var (
		sel                                selection
		applyRepeatables, noVerify, noLock bool
	)
	cmd := &cobra.Command{
		Use:   "adopt",
		Short: "Take over a database whose schema matches schema/ and schema.lock",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			opts := sel.options()
			if cmd.Flags().Changed("apply-repeatables") {
				opts = append(opts, modhouse.ApplyRepeatables(applyRepeatables))
			}
			opts = appendIf(opts, noVerify, modhouse.NoVerify())
			opts = appendIf(opts, noLock, modhouse.NoLock())
			p, err := eng.Adopt(cmd.Context(), opts...)

			return a.planResult(p, err, false)
		},
	}
	sel.add(cmd, true)
	f := cmd.Flags()
	f.BoolVar(&applyRepeatables, "apply-repeatables", false,
		"execute repeatables instead of only recording them (overrides adopt.apply_repeatables)")
	f.BoolVar(&noVerify, "no-verify", false, "skip the verification after adopting")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")

	return cmd
}

func (a *app) rollbackCommand() *cobra.Command {
	var (
		module                 string
		across, dryRun, noLock bool
	)
	cmd := &cobra.Command{
		Use:   "rollback [VERSION]",
		Short: "Roll back VERSION and newer versions of its module (default: the latest applied migration)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			var version int64
			if len(args) == 1 {
				v, err := parseVersion(args[0])
				if err != nil {
					return err
				}
				version = v
			}
			if across && version == 0 {
				return fmt.Errorf("%w: --across-modules needs a VERSION", errUsage)
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			opts := []modhouse.RunOption{modhouse.Modules(module)}
			opts = appendIf(opts, across, modhouse.AcrossModules())
			opts = appendIf(opts, dryRun, modhouse.DryRun())
			opts = appendIf(opts, noLock, modhouse.NoLock())
			p, err := eng.Rollback(cmd.Context(), version, opts...)
			if err != nil {
				return err
			}

			return a.output(p, func(w io.Writer) { printRollback(w, p.Steps, dryRun) }, "json")
		},
	}
	f := cmd.Flags()
	f.StringVar(&module, "module", "", "module of VERSION (cross-check) or of the latest migration")
	f.BoolVar(&across, "across-modules", false, "roll back every applied version >= VERSION in all modules")
	f.BoolVar(&dryRun, "dry-run", false, "print what would be rolled back")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")

	return cmd
}

func (a *app) reapplyCommand() *cobra.Command {
	var (
		module         string
		dryRun, noLock bool
	)
	cmd := &cobra.Command{
		Use:   "reapply VERSION",
		Short: "Run Down of VERSION as applied, then Up of its current file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			version, err := parseVersion(args[0])
			if err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			opts := []modhouse.RunOption{modhouse.Modules(module)}
			opts = appendIf(opts, dryRun, modhouse.DryRun())
			opts = appendIf(opts, noLock, modhouse.NoLock())
			p, err := eng.Reapply(cmd.Context(), version, opts...)
			if err != nil {
				return err
			}

			return a.output(p, func(w io.Writer) { printReapply(w, p, dryRun) }, "json")
		},
	}
	f := cmd.Flags()
	f.StringVar(&module, "module", "", "module of VERSION (cross-check)")
	f.BoolVar(&dryRun, "dry-run", false, "print what would run")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")

	return cmd
}

func (a *app) verifyCommand() *cobra.Command {
	var sel selection
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check that the objects of schema/ exist on the expected replicas",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			rep, err := eng.Verify(cmd.Context(), sel.options()...)
			if err != nil {
				return err
			}
			if err := a.output(rep, func(w io.Writer) { printVerify(w, rep) }, "json"); err != nil {
				return err
			}
			if !rep.OK() {
				return findings(errVerify)
			}

			return nil
		},
	}
	sel.add(cmd, true)

	return cmd
}

func (a *app) statusCommand() *cobra.Command {
	var sel selection
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show installed modules, applied and pending migrations, repeatables",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			st, err := eng.Status(cmd.Context(), sel.options()...)
			if err != nil {
				return err
			}

			return a.output(st, func(w io.Writer) { printStatus(w, st) }, "json")
		},
	}
	sel.add(cmd, false)

	return cmd
}

func (a *app) unlockCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "unlock",
		Short: "Delete the lock row unconditionally (after a crashed run)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat(); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			owner, err := eng.Unlock(cmd.Context())
			if err != nil {
				return err
			}
			if owner == "" {
				fprintf(a.s.stdout, "the lock was free\n")
			} else {
				fprintf(a.s.stdout, "removed the lock of %s\n", owner)
			}

			return nil
		},
	}
}

func parseVersion(s string) (int64, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%w: invalid version %q, want a migration timestamp such as 20260101120000", errUsage, s)
	}

	return v, nil
}

func appendIf(opts []modhouse.RunOption, cond bool, opt modhouse.RunOption) []modhouse.RunOption {
	if cond {
		return append(opts, opt)
	}

	return opts
}
