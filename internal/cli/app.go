package cli

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
)

// The output formats (--format).
const (
	formatText = "text"
	formatJSON = "json"
)

// app is the state shared by the commands of one invocation.
type app struct {
	s              *settings
	flags          *globalFlags
	configExplicit bool
	logger         *slog.Logger
	cfg            *config.Config
	runID          string
	started        bool            // cobra parsed the command and its flags (PersistentPreRunE)
	format         string          // of the outcome (outputFormat), also on a usage error
	result         any             // of the command (output)
	text           func(io.Writer) // prints result as text
}

// logLevels are the values of --log-level: the four levels, and warn for warning.
var logLevels = map[string]slog.Level{
	"debug":   slog.LevelDebug,
	"info":    slog.LevelInfo,
	"warning": slog.LevelWarn,
	"warn":    slog.LevelWarn,
	"error":   slog.LevelError,
}

func (a *app) initLogger(w io.Writer) error {
	level, ok := logLevels[strings.ToLower(a.flags.LogLevel)]
	if !ok {
		return fmt.Errorf("%w: --log-level must be debug, info, warning or error, got %q", errUsage,
			a.flags.LogLevel)
	}
	opts := &slog.HandlerOptions{Level: level}
	switch a.flags.LogFormat {
	case formatText:
		a.logger = slog.New(slog.NewTextHandler(w, opts))
	case "json":
		a.logger = slog.New(slog.NewJSONHandler(w, opts))
	default:
		return fmt.Errorf("%w: --log-format must be text or json, got %q", errUsage, a.flags.LogFormat)
	}

	return nil
}

// config loads modhouse.yaml once; precedence flags > MODHOUSE_* env > file > defaults.
func (a *app) config() (*config.Config, error) {
	if a.cfg != nil {
		return a.cfg, nil
	}
	c, err := config.Load(a.flags.Config, !a.configExplicit, nil)
	if err != nil {
		return nil, err
	}
	if err := c.CheckRules(); err != nil {
		return nil, err
	}
	c.ApplyEnv(nil)
	if a.flags.DSN != "" {
		c.SetDSN(a.flags.DSN)
	}
	if err := c.Connection.CheckDSN(); err != nil {
		return nil, err
	}
	a.cfg = c

	return c, nil
}

// engine creates the Engine of the project; with connect it also opens the database,
// which close releases.
func (a *app) engine(ctx context.Context, connect bool) (*engine.Engine, func(), error) {
	c, err := a.config()
	if err != nil {
		return nil, nil, err
	}
	var db *sql.DB
	closeDB := func() {}
	if connect {
		if db, err = c.Connection.Open(ctx, ""); err != nil {
			return nil, nil, err
		}
		closeDB = func() { _ = db.Close() }
	}
	eng, err := a.newEngine(c, db)
	if err != nil {
		closeDB()

		return nil, nil, err
	}

	return eng, closeDB, nil
}

// engineRun is the RunE of a command that works with the Engine: the Engine (connected
// to the database with connect), then fn.
func (a *app) engineRun(connect bool, fn func(cmd *cobra.Command, eng *engine.Engine) error,
) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		eng, done, err := a.engine(cmd.Context(), connect)
		if err != nil {
			return err
		}
		defer done()

		return fn(cmd, eng)
	}
}

func (a *app) newEngine(c *config.Config, db *sql.DB, extra ...engine.Option) (*engine.Engine, error) {
	fsys, err := modulesFS(c)
	if err != nil {
		return nil, err
	}

	return engine.New(db, fsys, a.engineOptions(c, extra...)...)
}

// modulesFS returns modules_dir of the config.
func modulesFS(c *config.Config) (fs.FS, error) {
	dir := c.ModulesPath()
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: modules_dir %s is not a directory", config.ErrInvalid, dir)
	}

	return os.DirFS(dir), nil
}

// engineOptions are the Engine options of the config and the logger of the CLI.
func (a *app) engineOptions(c *config.Config, extra ...engine.Option) []engine.Option {
	return slices.Concat(c.Options(), []engine.Option{engine.WithLogger(a.logger), engine.WithRunID(a.runID)},
		extra)
}

// selection holds the module selection flags (docs/spec/CLI.md, "Module selection
// flags").
type selection struct {
	modules  []string
	skipTags []string
}

func (s *selection) add(cmd *cobra.Command, skipTags bool) {
	cmd.Flags().StringSliceVar(&s.modules, "module", nil,
		"modules to select (comma-separated; empty items are ignored); default all")
	if skipTags {
		cmd.Flags().StringArrayVar(&s.skipTags, "skip-tag", nil,
			"skip schema objects with this tag and what references them (repeatable)")
	}
}

func (s *selection) options() []engine.RunOption {
	opts := []engine.RunOption{engine.Modules(s.modules...), engine.SkipTags(s.skipTags...)}

	return opts
}
