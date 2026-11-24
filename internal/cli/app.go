package cli

import (
	"context"
	"database/sql"
	"encoding/json"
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

const formatText = "text"

// app is the state shared by the commands of one invocation.
type app struct {
	s              *settings
	flags          *globalFlags
	configExplicit bool
	logger         *slog.Logger
	cfg            *config.Config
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

// The formats of commands besides text (checkFormat).
var (
	withJSON = []string{"json"}
	textOnly []string
)

// engineRun is the RunE of a command that works with the Engine: the --format check
// (text and formats), the Engine (connected to the database with connect), then fn.
func (a *app) engineRun(connect bool, formats []string,
	fn func(cmd *cobra.Command, eng *engine.Engine) error,
) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		if err := a.checkFormat(formats...); err != nil {
			return err
		}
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
	return slices.Concat(c.Options(), []engine.Option{engine.WithLogger(a.logger)}, extra)
}

// output prints v to the output of cmd as JSON or with text, depending on --format
// (checked by the command before any work, checkFormat).
func (a *app) output(cmd *cobra.Command, v any, text func(w io.Writer)) error {
	w := cmd.OutOrStdout()
	if a.flags.Format == formatText {
		text(w)

		return nil
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	return enc.Encode(v)
}

// checkFormat fails early, before any work, for an unsupported --format.
func (a *app) checkFormat(formats ...string) error {
	if a.flags.Format == formatText || slices.Contains(formats, a.flags.Format) {
		return nil
	}

	return fmt.Errorf("%w: --format %q is not supported by this command (use %s)", errUsage, a.flags.Format,
		strings.Join(append([]string{formatText}, formats...), ", "))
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
