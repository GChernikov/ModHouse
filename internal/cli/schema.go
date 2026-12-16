package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse/internal/config"
	"github.com/gchernikov/modhouse/internal/engine"
	"github.com/gchernikov/modhouse/internal/gitref"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/project"
)

func (a *app) dumpCommand() *cobra.Command {
	var (
		module, out string
		objects     []string
		portable    bool
	)
	cmd := &cobra.Command{
		Use:   "dump --module M",
		Short: "Write schema/ and schema.lock of a module from a live database",
		Args:  cobra.NoArgs,
		RunE: a.engineRun(true, func(cmd *cobra.Command, eng *engine.Engine) error {
			c, err := a.config()
			if err != nil {
				return err
			}
			if !portable {
				return fmt.Errorf("%w: --portable=false was removed: every dump is portable", errUsage)
			}
			opts := []engine.RunOption{engine.Objects(objects...)}
			if out != "" {
				abs, err := filepath.Abs(out)
				if err != nil {
					return err
				}
				// The previous files are those of the output, when it has them.
				schema, lock, err := loader.ReadDumpOutput(os.DirFS(filepath.Dir(abs)), filepath.Base(abs))
				if err != nil {
					return err
				}
				if schema != nil || lock != nil {
					opts = append(opts, engine.OutputFiles(schema, lock))
				}
			}
			d, err := eng.Dump(cmd.Context(), module, opts...)
			if err != nil {
				return err
			}
			if out, err = saveDump(c, eng, d, out); err != nil {
				return err
			}

			a.output(d, func(w io.Writer) { printDump(w, d, out) })

			return nil
		}),
	}
	f := cmd.Flags()
	f.StringVar(&module, "module", "", "module to dump (required)")
	f.StringSliceVar(&objects, "objects", nil, "dump only objects matching these glob patterns; "+
		"other files are kept and schema.lock is merged")
	f.StringVar(&out, "out", "", "schema directory to write (default: schema/ of the module); "+
		"schema.lock is written next to it")
	f.BoolVar(&portable, "portable", true, "no effect: every dump is portable (an earlier release needed it)")
	_ = cmd.MarkFlagRequired("module")

	return cmd
}

// saveDump writes the dump into out (default: schema/ of the module) and schema.lock
// next to it; it returns the schema directory written.
func saveDump(c *config.Config, eng *engine.Engine, d *engine.Dump, out string) (string, error) {
	if out != "" {
		parent := filepath.Dir(out)
		if err := os.MkdirAll(parent, 0o755); err != nil { //nolint:gosec // the operator's output directory
			return "", err
		}
		root, err := os.OpenRoot(parent)
		if err != nil {
			return "", err
		}
		defer root.Close()

		return out, d.Write(root, filepath.Base(out))
	}
	p, err := eng.Load()
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(c.ModulesPath())
	if err != nil {
		return "", err
	}
	defer root.Close()
	moduleDir := filepath.Clean(p.Module(d.Module).Dir)
	module, err := root.OpenRoot(moduleDir)
	if err != nil {
		return "", err
	}
	defer module.Close()
	out = filepath.Join(c.ModulesPath(), moduleDir, project.SchemaDir)

	return out, d.Write(module, project.SchemaDir)
}

func (a *app) diffCommand() *cobra.Command {
	var source, target string
	cmd := &cobra.Command{
		Use:   "diff --source DSN --target DSN",
		Short: "Compare the schemas of two databases",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.config()
			if err != nil {
				return err
			}
			open := func(dsn string) (*sql.DB, error) {
				conn := c.Connection
				conn.DSN, conn.Password = dsn, "" // the password of the connection is not theirs

				return conn.Open(cmd.Context(), "")
			}
			src, err := open(source)
			if err != nil {
				return err
			}
			defer src.Close()
			dst, err := open(target)
			if err != nil {
				return err
			}
			defer dst.Close()
			rep, err := engine.Diff(cmd.Context(), src, dst)
			if err != nil {
				return err
			}
			a.output(rep, func(w io.Writer) { printDiff(w, rep) })
			if !rep.OK() {
				return errDiff
			}

			return nil
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "DSN of the source database (required)")
	cmd.Flags().StringVar(&target, "target", "", "DSN of the target database (required)")
	_ = cmd.MarkFlagRequired("source")
	_ = cmd.MarkFlagRequired("target")

	return cmd
}

func (a *app) schemaCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "schema", Short: "Work with schema/ of modules"}
	var (
		modules []string
		baseRef string
	)
	refresh := &cobra.Command{
		Use:   "refresh [--module M]... [--base-ref REF]",
		Short: "Rewrite schema/ and schema.lock of the modules from their migrations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.config()
			if err != nil {
				return err
			}
			ref, err := requireBaseRef(baseRef, c)
			if err != nil {
				return err
			}
			base, err := gitref.FS(cmd.Context(), c.ModulesPath(), ref)
			if err != nil {
				return err
			}
			var ds []*engine.Dump
			var eng *engine.Engine
			err = a.scratch(cmd.Context(), c, func(db *sql.DB, more engine.NewDatabase) error {
				if eng, err = a.newEngine(c, db, engine.WithScratch(more)); err != nil {
					return err
				}
				ds, err = eng.RefreshSchemas(cmd.Context(), engine.BaseFS(base), engine.Modules(modules...))

				return err
			})
			if err != nil {
				return err
			}
			dirs := make([]string, len(ds))
			for i, d := range ds {
				if dirs[i], err = saveDump(c, eng, d, ""); err != nil {
					return err
				}
			}

			a.output(ds, func(w io.Writer) {
				for i, d := range ds {
					printDump(w, d, dirs[i])
				}
			})

			return nil
		},
	}
	refresh.Flags().StringSliceVar(&modules, "module", nil,
		"modules to refresh, repeatable or comma-separated (default: every module with schema/)")
	refresh.Flags().StringVar(&baseRef, "base-ref", "",
		"git ref with the schema before the new migrations (default: base_ref of the config)")
	cmd.AddCommand(refresh, a.dumpCommand(), a.schemaInstallCommand(), a.renderCommand())

	return cmd
}

// scratch runs fn on a new scratch database (test_environment only) and drops it; more
// creates further scratch databases.
func (a *app) scratch(ctx context.Context, c *config.Config,
	fn func(db *sql.DB, more engine.NewDatabase) error,
) (err error) {
	more, closeAdmin, err := c.ScratchDatabases(ctx, a.logger)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeAdmin()) }()
	db, drop, err := more(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, drop()) }()

	return fn(db, more)
}
