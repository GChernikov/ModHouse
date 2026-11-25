package cli

import (
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/check"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/gitref"
)

func (a *app) lintCommand() *cobra.Command {
	var (
		sel     selection
		baseRef string
	)
	cmd := &cobra.Command{
		Use:   "lint",
		Short: "Check the files: project errors and rules (no database)",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(false, func(cmd *cobra.Command, eng *engine.Engine) error {
			opts := sel.options()
			if baseRef != "" {
				c, err := a.config()
				if err != nil {
					return err
				}
				base, err := gitref.FS(cmd.Context(), c.ModulesPath(), baseRef)
				if err != nil {
					return err
				}
				opts = append(opts, engine.BaseFS(base))
			}
			rep, err := eng.Lint(cmd.Context(), opts...)
			if err != nil {
				return err
			}
			a.output(rep, func(w io.Writer) { printLint(w, rep) })
			if !rep.OK() {
				return fmt.Errorf("%w: %d error(s)", check.ErrLintFailed, rep.Errors())
			}

			return nil
		}),
	}
	sel.add(cmd, false)
	cmd.Flags().StringVar(&baseRef, "base-ref", "", "also check migration_order against this git ref")

	return cmd
}

func (a *app) planCommand() *cobra.Command {
	var (
		sel            selection
		adopt, explain bool
		to             string
	)
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Show what install (or adopt) would do; read-only",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			opts, err := withTarget(appendIf(sel.options(), explain, engine.Explain()), to)
			if err != nil {
				return err
			}
			plan := eng.Plan
			if adopt {
				plan = eng.PlanAdopt
			}
			p, err := plan(cmd.Context(), opts...)

			return a.planResult(p, err, nil)
		}),
	}
	sel.add(cmd, true)
	addTo(cmd, &to)
	cmd.Flags().BoolVar(&adopt, "adopt", false, "plan adopt instead of install")
	cmd.MarkFlagsMutuallyExclusive("adopt", "to")
	cmd.Flags().BoolVar(&explain, "explain", false,
		"explain the objects of bootstrapped modules: order class and why, references (from schema.lock)")

	return cmd
}

// planResult keeps a plan, also when it comes with findings, and returns err.
func (a *app) planResult(p *engine.Plan, err error, sql shownSQL) error {
	if p != nil {
		a.output(p, func(w io.Writer) { printPlan(w, p, sql) })
	}

	return err
}

func (a *app) installCommand() *cobra.Command {
	var (
		sel                                  selection
		dryRun, noVerify, outOfOrder, noLock bool
		showValues                           bool
		to                                   string
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install modules and apply pending migrations",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			opts, err := withTarget(sel.options(), to)
			if err != nil {
				return err
			}
			opts = appendIf(opts, dryRun, engine.DryRun())
			opts = appendIf(opts, noVerify, engine.NoVerify())
			opts = appendIf(opts, outOfOrder, engine.AllowOutOfOrder())
			opts = appendIf(opts, noLock, engine.NoLock())
			p, err := eng.Install(cmd.Context(), opts...)

			return a.planResult(p, err, shown(dryRun, showValues))
		}),
	}
	sel.add(cmd, true)
	addTo(cmd, &to)
	f := cmd.Flags()
	f.BoolVar(&dryRun, "dry-run", false, "print the statements that would run; execute and record nothing")
	f.BoolVar(&noVerify, "no-verify", false, "skip the verification after applying")
	f.BoolVar(&outOfOrder, "allow-out-of-order", false,
		"apply pending migrations older than the latest applied one (development databases)")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")
	addShowValues(cmd, &showValues)

	return cmd
}

// addTo adds --to VERSION to install and plan.
func addTo(cmd *cobra.Command, v *string) {
	cmd.Flags().StringVar(v, "to", "",
		"apply the pending migrations up to and including this version; the later ones stay pending")
}

// withTarget adds the target version of --to (none when empty) to opts.
func withTarget(opts []engine.RunOption, to string) ([]engine.RunOption, error) {
	if to == "" {
		return opts, nil
	}
	v, err := parseVersion(to)
	if err != nil {
		return nil, err
	}

	return append(opts, engine.To(v)), nil
}

// addShowValues adds --show-values to a command with --dry-run.
func addShowValues(cmd *cobra.Command, v *bool) {
	cmd.Flags().BoolVar(v, "show-values", false,
		"with --dry-run, print the values of variables instead of their placeholders")
}

// shown is the SQL printed by a dry run: the source, placeholders as written, or the
// prepared SQL with showValues; nil (no SQL) without dryRun.
func shown(dryRun, showValues bool) shownSQL {
	switch {
	case !dryRun:
		return nil
	case showValues:
		return func(sql, _ string) string { return sql }
	default:
		return func(_, source string) string { return source }
	}
}

func (a *app) adoptCommand() *cobra.Command {
	var (
		sel              selection
		noVerify, noLock bool
	)
	cmd := &cobra.Command{
		Use:   "adopt",
		Short: "Take over a database whose schema matches schema/ and schema.lock",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			opts := sel.options()
			opts = appendIf(opts, noVerify, engine.NoVerify())
			opts = appendIf(opts, noLock, engine.NoLock())
			p, err := eng.Adopt(cmd.Context(), opts...)

			return a.planResult(p, err, nil)
		}),
	}
	sel.add(cmd, true)
	f := cmd.Flags()
	f.BoolVar(&noVerify, "no-verify", false, "skip the verification after adopting")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")

	return cmd
}

func (a *app) rollbackCommand() *cobra.Command {
	var (
		module, from                       string
		across, dryRun, noLock, showValues bool
	)
	cmd := &cobra.Command{
		Use:   "rollback [--from VERSION]",
		Short: "Roll back VERSION and the newer versions of its module (default: the latest applied migration)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var version int64
			if from != "" {
				v, err := parseVersion(from)
				if err != nil {
					return err
				}
				version = v
			}
			if across && version == 0 {
				return fmt.Errorf("%w: --across-modules needs --from VERSION", errUsage)
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			opts := []engine.RunOption{engine.Modules(module)}
			opts = appendIf(opts, across, engine.AcrossModules())
			opts = appendIf(opts, dryRun, engine.DryRun())
			opts = appendIf(opts, noLock, engine.NoLock())
			p, err := eng.Rollback(cmd.Context(), version, opts...)
			if err != nil {
				return err
			}

			a.output(p, func(w io.Writer) { printRollback(w, p.Steps, shown(dryRun, showValues)) })

			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&from, "from", "", "roll back this version and the newer ones of its module (it is rolled back too)")
	f.StringVar(&module, "module", "", "module of VERSION (cross-check) or of the latest migration")
	f.BoolVar(&across, "across-modules", false, "roll back every applied version >= VERSION in all modules")
	f.BoolVar(&dryRun, "dry-run", false, "print what would be rolled back")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")
	addShowValues(cmd, &showValues)

	return cmd
}

func (a *app) reapplyCommand() *cobra.Command {
	var (
		module                     string
		dryRun, noLock, showValues bool
	)
	cmd := &cobra.Command{
		Use:   "reapply VERSION",
		Short: "Run Down of VERSION as applied, then Up of its current file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			version, err := parseVersion(args[0])
			if err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			opts := []engine.RunOption{engine.Modules(module)}
			opts = appendIf(opts, dryRun, engine.DryRun())
			opts = appendIf(opts, noLock, engine.NoLock())
			p, err := eng.Reapply(cmd.Context(), version, opts...)
			if err != nil {
				return err
			}

			a.output(p, func(w io.Writer) { printReapply(w, p, shown(dryRun, showValues)) })

			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&module, "module", "", "module of VERSION (cross-check)")
	f.BoolVar(&dryRun, "dry-run", false, "print what would run")
	f.BoolVar(&noLock, "no-lock", false, "do not take the Keeper lock")
	addShowValues(cmd, &showValues)

	return cmd
}

func (a *app) verifyCommand() *cobra.Command {
	var sel selection
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check that the objects of schema/ exist on the expected replicas",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			rep, err := eng.Verify(cmd.Context(), sel.options()...)
			if err != nil {
				return err
			}
			a.output(rep, func(w io.Writer) { printVerify(w, rep) })
			if !rep.OK() {
				return &engine.VerifyError{Report: rep}
			}

			return nil
		}),
	}
	sel.add(cmd, true)

	return cmd
}

func (a *app) statusCommand() *cobra.Command {
	var sel selection
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show installed modules, applied and pending migrations",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			st, err := eng.Status(cmd.Context(), sel.options()...)
			if err != nil {
				return err
			}

			a.output(st, func(w io.Writer) { printStatus(w, st) })

			return nil
		}),
	}
	sel.add(cmd, false)

	return cmd
}

func (a *app) unlockCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "unlock",
		Short: "Delete the lock row unconditionally (after a crashed run)",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			owner, err := eng.Unlock(cmd.Context())
			if err != nil {
				return err
			}
			res := struct {
				Owner string `json:"owner"` // of the removed lock; empty: the lock was free
			}{owner}
			a.output(res, func(w io.Writer) {
				if owner == "" {
					fprintf(w, "the lock was free\n")
				} else {
					fprintf(w, "removed the lock of %s\n", owner)
				}
			})

			return nil
		}),
	}
}

func parseVersion(s string) (int64, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("%w: invalid version %q, want a migration timestamp such as 20260101120000", errUsage, s)
	}

	return v, nil
}

func appendIf(opts []engine.RunOption, cond bool, opt engine.RunOption) []engine.RunOption {
	if cond {
		return append(opts, opt)
	}

	return opts
}
