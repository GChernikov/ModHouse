package cli

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/gchernikov/modhouse"
	"github.com/gchernikov/modhouse/internal/gitref"
	"github.com/gchernikov/modhouse/internal/testenv"
)

func (a *app) dumpCommand() *cobra.Command {
	var (
		module, out string
		objects     []string
	)
	cmd := &cobra.Command{
		Use:   "dump --module M",
		Short: "Generate schema/ and schema.lock of a module from the live database",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			eng, done, err := a.engine(cmd.Context(), true)
			if err != nil {
				return err
			}
			defer done()
			d, err := eng.Dump(cmd.Context(), module, modhouse.Objects(objects...))
			if err != nil {
				return err
			}

			return a.writeDump(eng, d, out)
		},
	}
	f := cmd.Flags()
	f.StringVar(&module, "module", "", "module to dump (required)")
	f.StringSliceVar(&objects, "objects", nil, "dump only objects matching these glob patterns; "+
		"other files are kept and schema.lock is merged")
	f.StringVar(&out, "out", "", "schema directory to write (default: schema/ of the module); "+
		"schema.lock is written next to it")
	_ = cmd.MarkFlagRequired("module")

	return cmd
}

// writeDump writes the dump into out (default: schema/ of the module) and schema.lock
// next to it.
func (a *app) writeDump(eng *modhouse.Engine, d *modhouse.Dump, out string) error {
	out, err := a.saveDump(eng, d, out)
	if err != nil {
		return err
	}

	if err := a.output(d, func(w io.Writer) { printDump(w, d, out) }, "json"); err != nil {
		return err
	}

	return restoreFindings(d)
}

// errRestore is the finding of a dump with placeholders to write by hand.
var errRestore = errors.New("write the placeholders listed above by hand, then run schema refresh again")

func restoreFindings(ds ...*modhouse.Dump) error {
	for _, d := range ds {
		if len(d.Restore) > 0 {
			return findings(errRestore)
		}
	}

	return nil
}

// saveDump writes the dump and returns the schema directory written.
func (a *app) saveDump(eng *modhouse.Engine, d *modhouse.Dump, out string) (string, error) {
	if out == "" {
		p, err := eng.Load()
		if err != nil {
			return "", err
		}
		out = filepath.Join(a.cfg.ModulesPath(), p.Module(d.Module).Dir, "schema")
	}

	return out, d.Write(out, filepath.Join(filepath.Dir(out), "schema.lock"))
}

func (a *app) diffCommand() *cobra.Command {
	var source, target string
	cmd := &cobra.Command{
		Use:   "diff --source DSN --target DSN",
		Short: "Compare the normalised DDL of two databases",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			c, err := a.config()
			if err != nil {
				return err
			}
			open := func(dsn string) (*sql.DB, error) {
				conn := c.Connection
				conn.DSN, conn.Hosts = dsn, nil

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
			rep, err := modhouse.Diff(cmd.Context(), src, dst, modhouse.StateTables{
				Versions: c.State.VersionsTable, Repeatables: c.State.RepeatableTable, Lock: c.State.LockTable,
			})
			if err != nil {
				return err
			}
			if err := a.output(rep, func(w io.Writer) { printDiff(w, rep) }, "json"); err != nil {
				return err
			}
			if !rep.OK() {
				return findings(errDiff)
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
		Use:   "refresh [--module M]... --base-ref REF",
		Short: "Regenerate schema/ and schema.lock: schema of REF + HEAD migrations, dumped",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.checkFormat("json"); err != nil {
				return err
			}
			c, err := a.config()
			if err != nil {
				return err
			}
			base, err := gitref.FS(cmd.Context(), c.ModulesPath(), baseRef)
			if err != nil {
				return err
			}
			var ds []*modhouse.Dump
			var eng *modhouse.Engine
			err = a.scratch(cmd.Context(), func(db *sql.DB, more modhouse.NewDatabase) error {
				if eng, err = a.newEngine(db, modhouse.WithScratch(more)); err != nil {
					return err
				}
				ds, err = eng.RefreshSchemas(cmd.Context(), base, modules...)

				return err
			})
			if err != nil {
				return err
			}
			dirs := make([]string, len(ds))
			for i, d := range ds {
				if dirs[i], err = a.saveDump(eng, d, ""); err != nil {
					return err
				}
			}

			err = a.output(ds, func(w io.Writer) {
				for i, d := range ds {
					printDump(w, d, dirs[i])
				}
			}, "json")
			if err != nil {
				return err
			}

			return restoreFindings(ds...)
		},
	}
	refresh.Flags().StringSliceVar(&modules, "module", nil,
		"modules to refresh, repeatable or comma-separated (default: every module with schema/)")
	refresh.Flags().StringVar(&baseRef, "base-ref", "", "git ref with the schema before the new migrations (required)")
	_ = refresh.MarkFlagRequired("base-ref")
	cmd.AddCommand(refresh)

	return cmd
}

// scratch runs fn on a new scratch database (test_environment only) and drops it; more
// creates further scratch databases.
func (a *app) scratch(ctx context.Context, fn func(db *sql.DB, more modhouse.NewDatabase) error) (err error) {
	c, err := a.config()
	if err != nil {
		return err
	}
	if !c.TestEnvironment {
		return testenv.ErrNotTestEnvironment
	}
	admin, err := c.Connection.Open(ctx, "")
	if err != nil {
		return err
	}
	defer admin.Close()
	env := &testenv.Env{Allowed: true, Admin: admin, Open: c.Connection.Open}
	if c.Topology.Mode == "cluster" {
		env.Cluster = c.Topology.Cluster
	}
	s, err := env.Create(ctx)
	if err != nil {
		return err
	}
	a.logger.InfoContext(ctx, "scratch database", "name", s.Name)
	defer func() { err = errors.Join(err, s.Close()) }() //nolint:contextcheck // see Scratch.Close

	more := func(ctx context.Context) (*sql.DB, func() error, error) {
		next, err := env.Create(ctx)
		if err != nil {
			return nil, nil, err
		}
		a.logger.InfoContext(ctx, "scratch database", "name", next.Name)

		return next.DB, next.Close, nil
	}

	return fn(s.DB, more)
}
