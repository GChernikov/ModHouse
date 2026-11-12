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

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/config"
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

func (a *app) initLogger() error {
	var level slog.Level
	if err := level.UnmarshalText([]byte(a.flags.LogLevel)); err != nil {
		return fmt.Errorf("--log-level: %w", err)
	}
	opts := &slog.HandlerOptions{Level: level}
	switch a.flags.LogFormat {
	case formatText:
		a.logger = slog.New(slog.NewTextHandler(a.s.stderr, opts))
	case "json":
		a.logger = slog.New(slog.NewJSONHandler(a.s.stderr, opts))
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
	names := make([]string, len(a.s.rules))
	for i, r := range a.s.rules {
		names[i] = r.Name()
	}
	if err := c.CheckRules(names...); err != nil {
		return nil, err
	}
	c.ApplyEnv(nil)
	if a.flags.DSN != "" {
		c.SetDSN(a.flags.DSN)
	}
	a.cfg = c

	return c, nil
}

// engine creates the Engine of the project; with connect it also opens the database,
// which close releases.
func (a *app) engine(ctx context.Context, connect bool) (*modhouse.Engine, func(), error) {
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
	eng, err := a.newEngine(db)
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
	fn func(cmd *cobra.Command, eng *modhouse.Engine) error,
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

func (a *app) newEngine(db *sql.DB, extra ...modhouse.Option) (*modhouse.Engine, error) {
	fsys, err := a.modulesFS()
	if err != nil {
		return nil, err
	}

	return modhouse.New(db, fsys, a.engineOptions(extra...)...)
}

// modulesFS returns modules_dir of the loaded config.
func (a *app) modulesFS() (fs.FS, error) {
	dir := a.cfg.ModulesPath()
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: modules_dir %s is not a directory", config.ErrInvalid, dir)
	}

	return os.DirFS(dir), nil
}

// engineOptions are the Engine options of the loaded config and the CLI settings.
func (a *app) engineOptions(extra ...modhouse.Option) []modhouse.Option {
	return slices.Concat(a.cfg.Options(),
		[]modhouse.Option{modhouse.WithLogger(a.logger), modhouse.WithRules(a.s.rules...)}, a.s.engine, extra)
}

// output prints v as JSON or with text, depending on --format; formats lists the
// formats of the command besides text.
func (a *app) output(v any, text func(w io.Writer), formats ...string) error {
	if err := a.checkFormat(formats...); err != nil {
		return err
	}
	if a.flags.Format == formatText {
		text(a.s.stdout)

		return nil
	}
	enc := json.NewEncoder(a.s.stdout)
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

func (s *selection) options() []modhouse.RunOption {
	opts := []modhouse.RunOption{modhouse.Modules(s.modules...), modhouse.SkipTags(s.skipTags...)}

	return opts
}
