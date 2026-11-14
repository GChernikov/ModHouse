package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/project"
)

func (a *app) newCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "new", Short: "Create files"}
	var module string
	mig := &cobra.Command{
		Use:   "migration --module M DESCRIPTION...",
		Short: "Create modules_dir/M/migrations/<UTC timestamp>_<description>.sql",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := a.checkFormat(); err != nil {
				return err
			}
			c, p, err := a.project(cmd.Context())
			if err != nil {
				return err
			}
			m := p.Module(module)
			if m == nil {
				return &engine.UnknownModuleError{Name: module}
			}
			f, err := p.NewMigration(m, strings.Join(args, "_"), time.Now())
			if err != nil {
				return err
			}
			path := filepath.Join(c.ModulesPath(), filepath.FromSlash(f.Path))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // source directory
				return err
			}
			if err := os.WriteFile(path, f.Content, 0o644); err != nil { //nolint:gosec // source file
				return err
			}
			fprintf(cmd.OutOrStdout(), "%s\n", path)

			return nil
		},
	}
	mig.Flags().StringVar(&module, "module", "", "module of the migration (required)")
	_ = mig.MarkFlagRequired("module")
	cmd.AddCommand(mig)

	return cmd
}

func (a *app) migrationCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "migration", Short: "Work with migration files"}
	cmd.AddCommand(&cobra.Command{
		Use:   "rebase FILE...",
		Short: "Rename migrations to fresh timestamps newer than all others, keeping their order",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := a.checkFormat(); err != nil {
				return err
			}
			c, p, err := a.project(cmd.Context())
			if err != nil {
				return err
			}
			root := c.ModulesPath()
			paths, err := fsPaths(root, args)
			if err != nil {
				return err
			}
			renames, err := p.Rebase(paths, time.Now())
			if err != nil {
				return fmt.Errorf("%s: %w", root, err)
			}
			for i, r := range renames {
				renames[i] = project.Rename{
					From: filepath.Join(root, filepath.FromSlash(r.From)),
					To:   filepath.Join(root, filepath.FromSlash(r.To)),
				}
				if _, err := os.Stat(renames[i].To); err == nil {
					return fmt.Errorf("%w: %s", errExists, renames[i].To)
				}
			}
			for _, r := range renames {
				if err := os.Rename(r.From, r.To); err != nil {
					return err
				}
				fprintf(cmd.OutOrStdout(), "%s -> %s\n", r.From, filepath.Base(r.To))
			}

			return nil
		},
	})

	return cmd
}

// fsPaths returns the paths of files in the fs.FS of the modules in root ("../x" for a
// file outside).
func fsPaths(root string, files []string) ([]string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(files))
	for i, f := range files {
		abs, err := filepath.Abs(f)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(absRoot, abs)
		if err != nil {
			return nil, err
		}
		out[i] = filepath.ToSlash(rel)
	}

	return out, nil
}

// project loads the config and the project without a database.
func (a *app) project(ctx context.Context) (*config.Config, *engine.Project, error) {
	c, err := a.config()
	if err != nil {
		return nil, nil, err
	}
	eng, done, err := a.engine(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	defer done()
	p, err := eng.Load()
	if errors.Is(err, engine.ErrNoModules) {
		return nil, nil, fmt.Errorf("%s: %w", c.ModulesPath(), err)
	}

	return c, p, err
}
