// Package cli provides the modhouse command-line interface as a reusable cobra command,
// so that wrappers can add their own commands, rules and hooks.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse"
)

// Exit codes of the CLI (docs/spec/CLI.md).
const (
	ExitCodeOK       = 0
	ExitCodeError    = 1
	ExitCodeFindings = 2
)

// GlobalFlags are the flags shared by all commands.
type GlobalFlags struct {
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
}

// WithOutput sets the writers for regular and error output (defaults: os.Stdout, os.Stderr).
func WithOutput(stdout, stderr io.Writer) Option {
	return func(s *settings) {
		s.stdout = stdout
		s.stderr = stderr
	}
}

// NewRootCommand builds the modhouse root command with all built-in subcommands.
func NewRootCommand(opts ...Option) *cobra.Command {
	s := &settings{stdout: os.Stdout, stderr: os.Stderr}
	for _, opt := range opts {
		opt(s)
	}

	flags := &GlobalFlags{}
	root := &cobra.Command{
		Use:           "modhouse",
		Short:         "Schema management for a shared ClickHouse data warehouse",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(s.stdout)
	root.SetErr(s.stderr)

	pf := root.PersistentFlags()
	pf.StringVar(&flags.Config, "config", envOr("MODHOUSE_CONFIG", "modhouse.yaml"), "config file")
	pf.StringVar(&flags.DSN, "dsn", os.Getenv("MODHOUSE_DSN"), "connection DSN; overrides the config")
	pf.StringVar(&flags.Format, "format", "text", "output format")
	pf.StringVar(&flags.LogLevel, "log-level", envOr("MODHOUSE_LOG_LEVEL", "info"), "debug | info | warn | error")
	pf.StringVar(&flags.LogFormat, "log-format", envOr("MODHOUSE_LOG_FORMAT", "text"), "text | json")

	root.AddCommand(newVersionCommand())

	return root
}

// Execute runs the command and maps the result to an exit code.
func Execute(ctx context.Context, cmd *cobra.Command) int {
	err := cmd.ExecuteContext(ctx)
	if err == nil {
		return ExitCodeOK
	}

	_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "error:", err)

	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}

	return ExitCodeError
}

// ExitError carries a specific exit code (e.g. ExitCodeFindings) out of a command.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }

func (e *ExitError) Unwrap() error { return e.Err }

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
