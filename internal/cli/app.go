package cli

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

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
	logFormat      string          // of stderr (outputFormat of --log-format), also on a usage error
	unknownCommand error           // an argument of a command that only has subcommands (refuseUnknown)
	messages       messages        // of the document: the warnings of the log
	stepsMu        sync.Mutex
	steps          []engine.RunStep // of the document: the journal events of the Engine of the command
}

// addStep adds a journal event of the Engine of the command to steps.
func (a *app) addStep(s engine.RunStep) {
	a.stepsMu.Lock()
	defer a.stepsMu.Unlock()
	a.steps = append(a.steps, s)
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
	eng, err := a.newEngine(c, db, engine.WithSteps(a.addStep))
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

// modulesFS returns modules_dir of the config. Its files are read inside the repository
// (the nearest folder above it with .git, modules_dir itself without one) through
// os.Root: a symlink is followed only there, the folder of a consumer brought in as a
// git submodule anywhere in the repository included (docs/spec/TESTS_FORMAT.md,
// "Contracts of consumers").
func modulesFS(c *config.Config) (fs.FS, error) {
	dir, err := filepath.Abs(c.ModulesPath())
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: modules_dir %s is not a directory", config.ErrInvalid, c.ModulesPath())
	}
	top := repositoryRoot(dir)
	root, err := os.OpenRoot(top)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(top, dir)
	if err != nil || rel == "." {
		return root.FS(), err
	}

	return fs.Sub(root.FS(), filepath.ToSlash(rel))
}

// repositoryRoot returns the nearest folder of dir or above it with .git (a folder, or
// the file of a worktree or a submodule), dir itself when there is none.
func repositoryRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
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
	return []engine.RunOption{engine.Modules(s.modules...), engine.SkipTags(s.skipTags...)}
}
