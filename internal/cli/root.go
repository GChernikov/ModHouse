// Package cli is the modhouse command-line interface: the root cobra command with all
// commands, and Execute, which prints the outcome and maps it to an exit code.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/server"
)

// Exit codes of the CLI (docs/spec/CLI.md).
const (
	ExitCodeOK       = 0
	ExitCodeError    = 1
	ExitCodeFindings = 2
)

// globalFlags are the flags shared by all commands.
type globalFlags struct {
	Config    string
	DSN       string
	Format    string
	Reports   []string
	LogLevel  string
	LogFormat string
}

// Option configures the root command.
type Option func(*settings)

type settings struct {
	stdout io.Writer
	stderr io.Writer
}

// WithOutput sets the writers for regular and error output (defaults: os.Stdout,
// os.Stderr).
func WithOutput(stdout, stderr io.Writer) Option {
	return func(s *settings) {
		s.stdout = stdout
		s.stderr = stderr
	}
}

// Execute runs the command of args, prints its outcome (docs/spec/CLI.md, "Output") and
// returns the exit code, which follows from the code of the error (exitCode).
func Execute(ctx context.Context, args []string, opts ...Option) int {
	root, a := newRoot(opts...) //nolint:contextcheck // the commands take ctx from ExecuteContextC
	root.SetArgs(args)
	a.format = outputFormat(args, "format", "MODHOUSE_FORMAT")
	a.logFormat = outputFormat(args, "log-format", "MODHOUSE_LOG_FORMAT")
	cmd, err := root.ExecuteContextC(ctx)
	if err != nil && !a.started && errcode.Code(err) == "" {
		err = errcode.Wrap("usage", err) // of cobra: a command, a flag, an argument
	}

	return a.finish(cmd, err, scanFlag(args, "report"))
}

// newRoot builds the modhouse root command with all built-in subcommands.
func newRoot(opts ...Option) (*cobra.Command, *app) {
	s := &settings{}
	for _, opt := range opts {
		opt(s)
	}

	a := &app{s: s, flags: &globalFlags{}, runID: engine.NewRunID()}
	root := &cobra.Command{
		Use:           "modhouse",
		Short:         "Schema management for a shared ClickHouse data warehouse",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(s.stdout)
	root.SetErr(s.stderr)

	pf := root.PersistentFlags()
	pf.StringVar(&a.flags.Config, "config", envOr("MODHOUSE_CONFIG", "modhouse.yaml"), "config file")
	pf.StringVar(&a.flags.DSN, "dsn", os.Getenv("MODHOUSE_DSN"), "connection DSN; overrides the config")
	pf.StringVar(&a.flags.Format, "format", envOr("MODHOUSE_FORMAT", formatText), "output format: text | json")
	pf.StringArrayVar(&a.flags.Reports, "report", nil, "also write the JSON document to a file: json=PATH (repeatable)")
	pf.StringVar(&a.flags.LogLevel, "log-level", envOr("MODHOUSE_LOG_LEVEL", "info"), "debug | info | warning | error")
	pf.StringVar(&a.flags.LogFormat, "log-format", envOr("MODHOUSE_LOG_FORMAT", "text"), "text | json")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		a.configExplicit = cmd.Flags().Changed("config") || os.Getenv("MODHOUSE_CONFIG") != ""
		if err := checkOutputFlags(a.flags); err != nil {
			return err
		}
		if err := cmd.ValidateRequiredFlags(); err != nil {
			return errcode.Wrap("usage", err)
		}
		if err := a.initLogger(cmd.ErrOrStderr()); err != nil {
			return err
		}
		a.started = true

		return nil
	}

	root.AddCommand(
		a.versionCommand(),
		a.lintCommand(),
		a.planCommand(),
		a.installCommand(),
		a.adoptCommand(),
		a.rollbackCommand(),
		a.reapplyCommand(),
		a.verifyCommand(),
		a.statusCommand(),
		a.unlockCommand(),
		a.diffCommand(),
		a.schemaCommand(),
		a.testCommand(),
		a.checkCommand(),
	)

	return root, a
}

// exitCode maps the outcome of a command to its exit code: a finding exits with
// ExitCodeFindings, another error with ExitCodeError.
func exitCode(err error) int {
	switch {
	case err == nil:
		return ExitCodeOK
	case server.IsFinding(err):
		return ExitCodeFindings
	default:
		return ExitCodeError
	}
}

var (
	errUsage      = errcode.New("usage", "invalid usage")
	errValidation = errcode.New("lint_failed", "validation failed")
	errVerify     = errcode.New("verify_failed", "verify found missing or misplaced objects")
	errDiff       = errcode.New("databases_differ", "the databases differ")
	errTests      = errcode.New("tests_failed", "tests failed")
	errConsistent = errcode.New("inconsistent", "schema and migrations are not consistent")
	errCheck      = errcode.New("check_failed", "the checks of the project did not pass")
	errCheckError = errcode.New("check_error", "a check of the project could not run")
)

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the modhouse version",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			v := struct {
				Version string `json:"version"`
			}{engine.Version}
			a.output(v, func(w io.Writer) { fprintf(w, "%s\n", v.Version) })

			return nil
		},
	}
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}

	return def
}

// scanFlag returns the values of a global flag in args before cobra parses them: an
// error of usage (an unknown flag, a missing value) stops cobra before the flags after
// it, and the outcome is still printed in the requested format.
func scanFlag(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if v, ok := strings.CutPrefix(arg, "--"+name+"="); ok {
			out = append(out, v)
		} else if arg == "--"+name && i+1 < len(args) {
			out = append(out, args[i+1])
			i++
		}
	}

	return out
}

// outputFormat is the value of a format flag in args, else of its variable, else text.
func outputFormat(args []string, flag, env string) string {
	if f := scanFlag(args, flag); len(f) > 0 {
		return f[len(f)-1]
	}

	return envOr(env, formatText)
}

// checkOutputFlags refuses a --format or --report the CLI cannot write.
func checkOutputFlags(f *globalFlags) error {
	if f.Format != formatText && f.Format != formatJSON {
		return fmt.Errorf("%w: --format must be text or json, got %q", errUsage, f.Format)
	}
	for _, r := range f.Reports {
		if _, ok := reportPath(r); !ok {
			return fmt.Errorf("%w: --report must be json=PATH, got %q", errUsage, r)
		}
	}

	return nil
}

// reportPath is the PATH of --report json=PATH.
func reportPath(report string) (string, bool) {
	path, ok := strings.CutPrefix(report, formatJSON+"=")

	return path, ok && path != ""
}
