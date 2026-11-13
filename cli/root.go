// Package cli provides the modhouse command-line interface as a reusable cobra command,
// so that wrappers can add their own rules (WithRules), engine options
// (WithEngineOptions) and commands; a command of a wrapper gets the config and the Engine
// of the invocation with Config and Engine.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/config"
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
	LogLevel  string
	LogFormat string
}

// Option configures the root command.
type Option func(*settings)

type settings struct {
	stdout io.Writer
	stderr io.Writer
	rules  []modhouse.Rule
	engine []modhouse.Option
}

// WithOutput sets the writers for regular and error output (defaults: os.Stdout,
// os.Stderr), as SetOut and SetErr of the root command do.
func WithOutput(stdout, stderr io.Writer) Option {
	return func(s *settings) {
		s.stdout = stdout
		s.stderr = stderr
	}
}

// WithRules adds custom validation rules; their names may be configured in the rules
// section of modhouse.yaml.
func WithRules(rules ...modhouse.Rule) Option {
	return func(s *settings) { s.rules = append(s.rules, rules...) }
}

// WithEngineOptions adds engine options applied after those from modhouse.yaml.
func WithEngineOptions(opts ...modhouse.Option) Option {
	return func(s *settings) { s.engine = append(s.engine, opts...) }
}

// NewRootCommand builds the modhouse root command with all built-in subcommands.
func NewRootCommand(opts ...Option) *cobra.Command {
	s := &settings{}
	for _, opt := range opts {
		opt(s)
	}

	a := &app{s: s, flags: &globalFlags{}}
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
	pf.StringVar(&a.flags.Format, "format", "text", "output format")
	pf.StringVar(&a.flags.LogLevel, "log-level", envOr("MODHOUSE_LOG_LEVEL", "info"), "debug | info | warn | error")
	pf.StringVar(&a.flags.LogFormat, "log-format", envOr("MODHOUSE_LOG_FORMAT", "text"), "text | json")
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		a.configExplicit = cmd.Flags().Changed("config") || os.Getenv("MODHOUSE_CONFIG") != ""
		if err := a.initLogger(cmd.ErrOrStderr()); err != nil {
			return err
		}
		cmd.SetContext(context.WithValue(cmd.Context(), appKey{}, a))

		return nil
	}

	root.AddCommand(
		newVersionCommand(),
		a.validateCommand(),
		a.planCommand(),
		a.installCommand(),
		a.adoptCommand(),
		a.rollbackCommand(),
		a.reapplyCommand(),
		a.verifyCommand(),
		a.statusCommand(),
		a.unlockCommand(),
		a.dumpCommand(),
		a.diffCommand(),
		a.schemaCommand(),
		a.testCommand(),
		a.checkCommand(),
		a.newCommand(),
		a.migrationCommand(),
	)

	return root
}

// appKey is the context key of the app of an invocation.
type appKey struct{}

var errNoRoot = errors.New("not run by a root command of cli.NewRootCommand")

// fromCommand returns the app of the invocation of cmd.
func fromCommand(cmd *cobra.Command) (*app, error) {
	if ctx := cmd.Context(); ctx != nil {
		if a, ok := ctx.Value(appKey{}).(*app); ok {
			return a, nil
		}
	}

	return nil, errNoRoot
}

// Config returns the config of the invocation of cmd, a command a wrapper added to the
// root command of NewRootCommand: modhouse.yaml (--config) with the MODHOUSE_* variables
// and --dsn applied. It needs the PersistentPreRunE of the root command, so cmd must
// not define its own.
func Config(cmd *cobra.Command) (*config.Config, error) {
	a, err := fromCommand(cmd)
	if err != nil {
		return nil, err
	}

	return a.config()
}

// Engine returns the Engine of the project of the invocation of cmd (see Config) with
// the options of the config and of the root command (WithRules, WithEngineOptions) and
// the logger of --log-level / --log-format; with connect it also opens the database,
// which close releases.
func Engine(cmd *cobra.Command, connect bool) (*modhouse.Engine, func(), error) {
	a, err := fromCommand(cmd)
	if err != nil {
		return nil, nil, err
	}

	return a.engine(cmd.Context(), connect)
}

// Execute runs the command and maps the result to an exit code: ExitError carries its
// code, findings (modhouse.IsFinding) exit with ExitCodeFindings, other errors with
// ExitCodeError. An error of the server with a known code gets a hint line.
func Execute(ctx context.Context, cmd *cobra.Command) int {
	err := cmd.ExecuteContext(ctx)
	if err == nil {
		return ExitCodeOK
	}

	w := cmd.ErrOrStderr()
	var verr *modhouse.ValidationError
	if errors.As(err, &verr) {
		printViolations(w, verr.Violations)
	}
	_, _ = fmt.Fprintln(w, "error:", err)
	if hint := server.Explain(err); hint != "" {
		_, _ = fmt.Fprintln(w, "hint:", hint)
	}

	var exitErr *ExitError
	switch {
	case errors.As(err, &exitErr):
		return exitErr.Code
	case modhouse.IsFinding(err):
		return ExitCodeFindings
	default:
		return ExitCodeError
	}
}

// ExitError carries a specific exit code (e.g. ExitCodeFindings) out of a command.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }

func (e *ExitError) Unwrap() error { return e.Err }

var (
	errUsage      = errors.New("invalid usage")
	errExists     = errors.New("already exists")
	errValidation = errors.New("validation failed")
	errVerify     = errors.New("verify found missing or misplaced objects")
	errDiff       = errors.New("the databases differ")
	errTests      = errors.New("tests failed")
	errConsistent = errors.New("schema and migrations are not consistent")
	errCheck      = errors.New("the checks of the project did not pass")
)

// findings returns an ExitError with ExitCodeFindings.
func findings(err error) error {
	return &ExitError{Code: ExitCodeFindings, Err: err}
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the modhouse version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), modhouse.Version)

			return err
		},
	}
}

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}

	return def
}
