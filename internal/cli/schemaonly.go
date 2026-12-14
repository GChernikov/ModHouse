package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/project"
)

func (a *app) renderCommand() *cobra.Command {
	var (
		sel selection
		out string
	)
	cmd := &cobra.Command{
		Use:   "render --module M --out FILE",
		Short: "Write schema/ of modules as one SQL file for this environment, without changing the database",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			c, err := a.config()
			if err != nil {
				return err
			}
			if err := checkRenderPath(c, eng, out); err != nil {
				return err
			}
			session, err := c.Connection.SessionSettings()
			if err != nil {
				return err
			}
			res, err := eng.Render(cmd.Context(), session, sel.options()...)
			if err != nil {
				return err
			}
			if err := writePrivate(out, res.SQL); err != nil {
				return err
			}
			res.File = out
			a.output(res, func(w io.Writer) {
				fprintf(w, "%d object(s), %d statement(s) for database %s written to %s (it may hold secrets)\n",
					res.Objects, res.Statements, res.Database, res.File)
			})

			return nil
		}),
	}
	sel.add(cmd, false)
	cmd.Flags().StringVar(&out, "out", "", "the .sql file to write, readable by its owner only (required)")
	_ = cmd.MarkFlagRequired("module")
	_ = cmd.MarkFlagRequired("out")

	return cmd
}

func (a *app) schemaInstallCommand() *cobra.Command {
	var sel selection
	cmd := &cobra.Command{
		Use:   "install --module M",
		Short: "Create schema/ of modules in an empty database, without state tables or migrations",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			res, err := eng.InstallSchema(cmd.Context(), sel.options()...)
			if res != nil {
				a.output(res, func(w io.Writer) {
					fprintf(w, "%s: %d object(s) in database %s\n", res.Outcome, res.Objects, res.Database)
					for _, d := range res.InitialData {
						fprintf(w, "initial data of %s: %d row(s)\n", d.Object, d.Rows)
					}
				})
			}

			return err
		}),
	}
	sel.add(cmd, false)
	_ = cmd.MarkFlagRequired("module")

	return cmd
}

// checkRenderPath refuses an output that is no .sql file, or that a module would read as
// its own: the file holds values of the environment and is no source.
func checkRenderPath(c *config.Config, eng *engine.Engine, out string) error {
	if filepath.Ext(out) != ".sql" {
		return fmt.Errorf("%w: --out must be a .sql file, got %q", errUsage, out)
	}
	dir, err := realDir(out)
	if err != nil {
		return fmt.Errorf("%w: --out: %w", errUsage, err)
	}
	p, err := eng.Load()
	if err != nil {
		return err
	}
	modules, err := filepath.EvalSymlinks(c.ModulesPath())
	if err != nil {
		return err
	}
	if modules, err = filepath.Abs(modules); err != nil {
		return err
	}
	for _, m := range p.Modules {
		for _, sub := range []string{
			project.SchemaDir, project.MigrationsDir, project.TestsDir, project.InitialDataDir,
		} {
			own := filepath.Join(modules, filepath.FromSlash(m.Dir), sub)
			if rel, err := filepath.Rel(own, dir); err == nil && rel != ".." &&
				!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("%w: --out %s is in %s/ of module %s", errUsage, out, sub, m.Name)
			}
		}
	}

	return nil
}

// realDir is the directory of path, absolute, its symbolic links followed.
func realDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(filepath.Dir(abs))
}

// writePrivate replaces the file at path with content, readable by its owner only, once
// all of it is written: an error leaves the previous file.
func writePrivate(path, content string) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".modhouse-render-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	if _, err := f.WriteString(content); err != nil {
		return errors.Join(err, f.Close())
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}

	return os.Rename(f.Name(), path)
}
