package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/config"
	"github.com/gchernikov/modhouse/internal/project"
)

// versionLayout is the layout of a migration version (UTC timestamp).
const versionLayout = "20060102150405"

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
			desc := strings.Join(args, "_")
			if strings.ContainsAny(desc, `/\`) || strings.ContainsFunc(desc, func(r rune) bool { return r <= ' ' }) {
				return fmt.Errorf("%w: invalid description %q, no path separators or whitespace", errUsage, desc)
			}
			c, p, err := a.project(cmd.Context())
			if err != nil {
				return err
			}
			m := p.Module(module)
			if m == nil {
				return &modhouse.UnknownModuleError{Name: module}
			}
			version := time.Now().UTC().Format(versionLayout)
			if owner := versionOwner(p, version); owner != "" {
				return fmt.Errorf("%w: version %s in module %s; try again in a second", errExists, version, owner)
			}
			dir := filepath.Join(c.ModulesPath(), m.Dir, project.MigrationsDir)
			if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // source directory
				return err
			}
			path := filepath.Join(dir, version+"_"+desc+".sql")
			header := fmt.Sprintf("-- %s: %s\n-- Statements must be idempotent (IF [NOT] EXISTS). "+
				"Add a goose Down section to allow rollback.\n\n", m.Name, desc)
			if err := os.WriteFile(path, []byte(header), 0o644); err != nil { //nolint:gosec // source file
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
			renames, err := rebase(c.ModulesPath(), p, args, time.Now().UTC())
			if err != nil {
				return err
			}
			for _, r := range renames {
				if _, err := os.Stat(r.to); err == nil {
					return fmt.Errorf("%w: %s", errExists, r.to)
				}
			}
			for _, r := range renames {
				if err := os.Rename(r.from, r.to); err != nil {
					return err
				}
				fprintf(cmd.OutOrStdout(), "%s -> %s\n", r.from, filepath.Base(r.to))
			}

			return nil
		},
	})

	return cmd
}

type rename struct{ from, to string }

// rebase gives the files consecutive versions from max(now, newest other migration +
// 1s), in their current order; root is modules_dir of the project.
func rebase(root string, p *modhouse.Project, files []string, now time.Time) ([]rename, error) {
	byPath := make(map[string]*modhouse.Migration)
	var others []int64
	for _, m := range p.Modules {
		for _, mig := range m.Migrations {
			abs, err := filepath.Abs(filepath.Join(root, filepath.FromSlash(mig.Path)))
			if err != nil {
				return nil, err
			}
			byPath[abs] = mig
		}
	}
	var selected []*modhouse.Migration
	paths := make(map[*modhouse.Migration]string)
	for _, f := range files {
		abs, err := filepath.Abs(f)
		if err != nil {
			return nil, err
		}
		mig, ok := byPath[abs]
		if !ok || !mig.Valid {
			return nil, fmt.Errorf("%w: %s is not a migration of the project in %s", errUsage, f, root)
		}
		if _, dup := paths[mig]; !dup {
			selected = append(selected, mig)
			paths[mig] = abs
		}
	}
	for _, mig := range byPath {
		if _, ok := paths[mig]; !ok && mig.Valid {
			others = append(others, mig.Version)
		}
	}
	slices.SortFunc(selected, func(x, y *modhouse.Migration) int {
		return cmp.Or(cmp.Compare(x.Version, y.Version), cmp.Compare(x.Path, y.Path))
	})

	next := now.Truncate(time.Second)
	if len(others) > 0 {
		newest, err := time.Parse(versionLayout, strconv.FormatInt(slices.Max(others), 10))
		if err != nil {
			return nil, err
		}
		if !next.After(newest) {
			next = newest.Add(time.Second)
		}
	}
	out := make([]rename, len(selected))
	for i, mig := range selected {
		name := next.Format(versionLayout) + "_" + mig.Description + ".sql"
		out[i] = rename{from: paths[mig], to: filepath.Join(filepath.Dir(paths[mig]), name)}
		next = next.Add(time.Second)
	}

	return out, nil
}

// project loads the config and the project without a database.
func (a *app) project(ctx context.Context) (*config.Config, *modhouse.Project, error) {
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
	if errors.Is(err, modhouse.ErrNoModules) {
		return nil, nil, fmt.Errorf("%s: %w", c.ModulesPath(), err)
	}

	return c, p, err
}

func versionOwner(p *modhouse.Project, version string) string {
	for _, m := range p.Modules {
		for _, mig := range m.Migrations {
			if strconv.FormatInt(mig.Version, 10) == version {
				return m.Name
			}
		}
	}

	return ""
}
