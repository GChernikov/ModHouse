package modhouse

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing/fstest"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// ErrDatabaseNotEmpty is returned by InstallScratch and RefreshSchema when the database
// has objects.
var ErrDatabaseNotEmpty = errors.New("needs an empty scratch database")

// RefreshSchemas regenerates schema/ and schema.lock of several modules with one
// scratch install (docs/spec/CLI.md, "schema refresh"): InstallScratch of the modules
// (Modules, with their dependencies) from BaseFS with the real values of the variables,
// recording
// which module created each object (Owners) and every script it ran, the proof of the
// object graph against the server (GraphError), then the dump of each module in the
// order given. An object whose canonical DDL equals its schema.lock entry keeps its file
// and entry verbatim; the file of another one is the statement that defined it last,
// with its placeholders (sqlfile.History; *ProvenanceError when that cannot be), and the
// written files are proven by an install into a second scratch database (WithScratch)
// compared with the first (*ProofError; docs/DESIGN.md, "Schema refresh"). Without
// Modules: every module with schema files. The caller creates and drops the scratch
// database.
func (e *Engine) RefreshSchemas(ctx context.Context, opts ...RunOption) ([]*Dump, error) {
	ro := newRunOptions(opts)
	modules := ro.modules
	if len(modules) == 0 {
		p, err := e.Load()
		if err != nil {
			return nil, err
		}
		for _, m := range p.Modules {
			if len(m.SchemaFiles()) > 0 {
				modules = append(modules, m.Name)
			}
		}
		if len(modules) == 0 {
			return nil, ErrNoSchema
		}
	}
	owners := make(map[string]string)
	var scripts []sqlfile.Script
	if err := e.InstallScratch(ctx, BaseFS(ro.base), Modules(modules...), Owners(owners),
		recordHistory(&scripts)); err != nil {
		return nil, err
	}
	head, err := e.ForScratch(ctx)
	if err != nil {
		return nil, err
	}
	if err := head.proveGraph(ctx); err != nil {
		return nil, err
	}
	pv := &provenance{e: head, scripts: scripts, origins: sqlfile.History(scripts)}
	ro = newRunOptions([]RunOption{Owners(owners)})
	var (
		p       *Project
		out     = make([]*Dump, 0, len(modules))
		changed bool
	)
	for _, m := range modules {
		var d *Dump
		if p, d, err = head.dump(ctx, m, ro, pv); err != nil {
			return nil, err
		}
		out = append(out, d)
		changed = changed || len(d.changed) > 0
		// The version that wrote the entries: kept when every entry is kept.
		if m := p.Module(d.Module); len(d.changed) == 0 && m.Lock != nil {
			d.Lock.ServerVersion = m.Lock.ServerVersion
		}
	}
	if len(pv.problems) > 0 {
		return nil, &ProvenanceError{Problems: pv.problems}
	}
	if changed {
		if err := head.prove(ctx, p, out); err != nil {
			return nil, err
		}
	}
	if err := e.proveOrder(ctx, out); err != nil {
		return nil, err
	}

	return out, nil
}

// provenance is what schema refresh knows of the objects of its scratch install: the
// scripts the install ran and the origin of every object (sqlfile.History).
type provenance struct {
	e        *Engine // with the values of the install
	scripts  []sqlfile.Script
	origins  map[string]*sqlfile.Origin
	problems []ProvenanceProblem
}

// fromHistory returns the file and the schema.lock entry of a changed object from its
// history (docs/DESIGN.md, "Schema refresh"); entry is its canonical DDL (LockDDL):
//
//   - a full CREATE changed by nothing but its name: the schema file that ran it
//     verbatim, or the statement (a migration, a renamed object) with the final name,
//     IF NOT EXISTS where idempotent_ddl needs it and ON CLUSTER where cluster is set;
//     the placeholders of the statement are written into the entry by position
//     (ddl.Template); ran reports the schema file the install ran, byte for byte;
//   - otherwise (ALTERed after its definition, CREATE … AS, no definition seen): ""
//     (dumped from the server) when no statement of its history has a placeholder, a
//     problem when one has.
func (pv *provenance) fromHistory(ctx context.Context, k *ddl.Canonicalizer, module, name, entry, cluster string,
) (string, string, bool, error) {
	o := pv.origins[name]
	problem := func(l sqlfile.Located, reason string) {
		pv.problems = append(pv.problems, ProvenanceProblem{
			Module: module, Object: name, Path: pv.scripts[l.Script].Path, Line: l.Line, Reason: reason,
		})
	}
	switch {
	case o == nil:
		return "", entry, false, nil
	case o.Verbatim():
		def := o.Definition.Source(pv.scripts)
		t, err := ddl.Template(ctx, k, entry, def, pv.e.lookup(), pv.e.isVar)
		if te := (*ddl.TemplateError)(nil); errors.As(err, &te) {
			problem(o.Definition, err.Error())
		} else if err != nil {
			return "", "", false, fmt.Errorf("%s: %w", name, err)
		}
		if sc := pv.scripts[o.Definition.Script]; sc.Schema && !o.Renamed {
			return sc.Raw, t, true, nil
		}

		return ddl.OnCluster(sqlfile.NameEdit(def, name), name, cluster) + ";\n", t, false, nil
	}
	if l, ok := o.Templated(pv.scripts, pv.e.isVar); ok {
		why := "it is defined by CREATE … AS"
		if len(o.Altered) > 0 {
			a := o.Altered[0]
			why = fmt.Sprintf("it is changed by ALTER (%s:%d) after its definition", pv.scripts[a.Script].Path, a.Line)
		}
		problem(l, "a placeholder in the history of the object and "+why+
			": redefine the object with a full CREATE in a migration")
	}

	return "", entry, false, nil
}

// defined returns the Keeper arguments of the replicated engine as the definition of
// the object wrote them, "" when it left them out (sqlfile.ReplicatedArgs); nil without
// a definition or such an engine.
func (pv *provenance) defined(name string) *string {
	o := pv.origins[name]
	if o == nil {
		return nil
	}
	args, ok := sqlfile.ReplicatedArgs(o.Definition.Tokens)
	if !ok {
		return nil
	}

	return &args
}

// dropRank orders the creation proveOrder reverses: passive objects, triggers, then
// initiators (as install does).
func dropRank(o *object) int {
	switch o.class.Class {
	case ddl.Passive:
		return 0
	case ddl.Initiator:
		return 2
	default:
		return 1
	}
}

// isVar reports whether a placeholder is a variable of the sources (not the database).
func (e *Engine) isVar(ph envsub.Placeholder) bool { return ph.Name != e.opts.dump.DatabaseVar }

// lookup returns the values of the variables (none without WithVars).
func (e *Engine) lookup() envsub.Lookup {
	if e.opts.vars == nil {
		return func(string) (string, bool) { return "", false }
	}

	return e.opts.vars.LookupVar
}

// ProvenanceError is returned by schema refresh when the file of a changed object cannot
// come from the statement that defined it (docs/DESIGN.md, "Schema refresh"): a
// placeholder in the history of an object whose definition is not one statement, or a
// placeholder whose value is ambiguous in the DDL of the server. Nothing is written.
type ProvenanceError struct {
	Problems []ProvenanceProblem
}

// ProvenanceProblem is one object of a ProvenanceError, at the statement of its history
// with the placeholder.
type ProvenanceProblem struct {
	Module string `json:"module"`
	Object string `json:"object"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

func (p ProvenanceProblem) String() string {
	return fmt.Sprintf("%s/%s (%s:%d): %s", p.Module, p.Object, p.Path, p.Line, p.Reason)
}

func (e *ProvenanceError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = "  " + p.String()
	}

	return "schema refresh cannot take these objects from the statements that defined them:\n" +
		strings.Join(parts, "\n")
}

func (*ProvenanceError) finding() {}

// ErrNoScratch is returned by RefreshSchemas when the file of a changed object is not a
// schema file the install ran and the Engine has no WithScratch for the proof.
var ErrNoScratch = errors.New("schema refresh needs a second scratch database (WithScratch) " +
	"to prove the files of changed objects")

// ProofError is returned by schema refresh when the written schema/, installed into a
// second scratch database, differs from the first one (a file that does not create what
// the history created), or when a schema.lock entry, its placeholders expanded, differs
// from its object. Nothing is written.
type ProofError struct {
	Diffs []DDLDiff
}

func (e *ProofError) Error() string {
	parts := make([]string, len(e.Diffs))
	for i, d := range e.Diffs {
		parts[i] = "  " + d.Object + " (- history, + written)\n    " + strings.ReplaceAll(d.Diff, "\n", "\n    ")
		if ddl.NullableOnly(d.Source, d.Target) {
			parts[i] += "\n    " + ddl.NullableFact
		}
	}

	return "the written schema does not reproduce the history:\n" + strings.Join(parts, "\n")
}

func (*ProofError) finding() {}

// prove compares every changed object of dumps with the object of e's database (the
// history), canonical DDL formatted by e's server: its lock entry with the placeholders
// expanded, and, unless its file is the schema file the install ran, the object an
// install of the modules with their schema/ and schema.lock as the dumps write them
// creates in a second scratch database.
func (e *Engine) prove(ctx context.Context, p *Project, dumps []*Dump) error {
	k, err := ddl.NewCanonicalizer(ctx, e.db, nil)
	if err != nil {
		return err
	}
	history, err := canonicalDDL(ctx, e.db, e.db, e.opts.tables)
	if err != nil {
		return err
	}
	written, err := e.installWritten(ctx, p, dumps)
	if err != nil {
		return err
	}
	rep := &ProofError{}
	differs := func(object, a, b string) error {
		same, err := k.Same(ctx, a, b)
		if err == nil && !same {
			rep.Diffs = append(rep.Diffs, DDLDiff{Object: object, Source: a, Target: b, Diff: k.LineDiff(ctx, a, b)})
		}

		return err
	}
	for _, d := range dumps {
		for _, name := range slices.Sorted(maps.Keys(d.changed)) {
			obj := d.Module + "/" + name
			if !d.ran[name] {
				if err := differs(obj, history[name], written[name]); err != nil {
					return err
				}
			}
			entry, err := e.lockDDL(ctx, k, d.Lock.Objects[name].DDL)
			if err != nil {
				return fmt.Errorf("schema.lock of %s: %w", obj, err)
			}
			if err := differs(obj+" (schema.lock)", history[name], entry); err != nil {
				return err
			}
		}
	}
	if len(rep.Diffs) > 0 {
		return rep
	}

	return nil
}

// installWritten installs the modules of dumps, with their schema/ and schema.lock as
// the dumps write them, into a second scratch database and returns its canonical DDL
// formatted by e's server; none when every changed file is a schema file the install
// ran.
func (e *Engine) installWritten(ctx context.Context, p *Project, dumps []*Dump) (map[string]string, error) {
	if !slices.ContainsFunc(dumps, func(d *Dump) bool {
		for name := range d.changed {
			if !d.ran[name] {
				return true
			}
		}

		return false
	}) {
		return map[string]string{}, nil
	}
	if e.opts.scratch == nil {
		return nil, ErrNoScratch
	}
	fsys, err := writtenFS(e.fsys, p, dumps)
	if err != nil {
		return nil, err
	}
	db, drop, err := e.opts.scratch(ctx)
	if err != nil {
		return nil, err
	}
	modules := make([]string, len(dumps))
	for i, d := range dumps {
		modules[i] = d.Module
	}
	proof := &Engine{db: db, fsys: fsys, opts: e.opts}
	if err := proof.InstallScratch(ctx, Modules(modules...)); err != nil {
		return nil, errors.Join(fmt.Errorf("install of the written schema: %w", err), drop())
	}
	written, err := canonicalDDL(ctx, db, e.db, e.opts.tables)

	return written, errors.Join(err, drop())
}

// writtenFS is fsys with schema/ and schema.lock of the modules of dumps as the dumps
// write them.
func writtenFS(fsys fs.FS, p *Project, dumps []*Dump) (fstest.MapFS, error) {
	out := fstest.MapFS{}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		out[name] = &fstest.MapFile{Data: data}

		return err
	})
	if err != nil {
		return nil, err
	}
	for _, d := range dumps {
		dir := p.Module(d.Module).Dir
		schema := path.Join(dir, "schema") + "/"
		for name := range out {
			if strings.HasPrefix(name, schema) && path.Ext(name) == ".sql" {
				delete(out, name)
			}
		}
		for _, f := range d.Files {
			out[schema+f.Path] = &fstest.MapFile{Data: f.Content}
		}
		out[path.Join(dir, loader.LockFile)] = &fstest.MapFile{Data: d.Lock.Marshal()}
	}

	return out, nil
}

// proveOrder drops the objects of the dumps from the scratch database in the reverse of
// the order their schema.lock gives (After), with check_referential_table_dependencies:
// a refusal (*ddl.UnprovedOrderError) is an object that depends on another without an
// edge in the lock, which install could create before it. As install creates the
// initiators last, they are dropped first.
func (e *Engine) proveOrder(ctx context.Context, dumps []*Dump) error {
	var nodes []*object
	for _, d := range dumps {
		for name, lo := range d.Lock.Objects {
			nodes = append(nodes, &object{
				module: d.Module, name: name, kind: lo.Kind, after: slices.Sorted(maps.Keys(lo.After)),
				class: ddl.ClassOf{Class: ddl.Class(lo.Class)},
			})
		}
	}
	sorted, err := topo(nodes, func(a, b *object) int {
		return cmp.Or(cmp.Compare(dropRank(a), dropRank(b)), cmp.Compare(a.name, b.name))
	})
	if err != nil {
		return err
	}
	drops := make([]ddl.Dropped, 0, len(sorted))
	for _, o := range slices.Backward(sorted) {
		drops = append(drops, ddl.Dropped{Name: o.name, Kind: o.kind})
	}
	on := ""
	if e.opts.topology.IsCluster() {
		on = " ON CLUSTER " + sqlfile.QuoteString(e.opts.topology.Cluster)
	}
	settings, err := state.DDLSettings(e.opts.topology.IsCluster(), e.opts.topology.Settings)
	if err != nil {
		return err
	}

	return ddl.DropInOrder(ctx, e.db, drops, on, settings) //nolint:wrapcheck // names the object
}

// ErrNoSchema is returned by RefreshSchemas when no module has schema files.
var ErrNoSchema = errors.New("no module has schema files")

// InstallScratch installs the selected modules (with their dependencies) into the
// Engine's database, which must be an empty scratch database: first from BaseFS, the
// modules at an earlier revision (none or without the modules: skipped), then the
// Engine's modules on top, so that new migrations and changed repeatables run. Every
// object is installed unless SkipTags is given, in order C by the references of the
// schema files (schema.lock is what schema refresh writes). With DumpConfig.DatabaseVar, that
// variable is set to the scratch database. No verify, no lock. Used by schema refresh
// and check consistency.
func (e *Engine) InstallScratch(ctx context.Context, opts ...RunOption) error {
	if e.db == nil {
		return ErrNoDatabase
	}
	tables, err := ddl.Tables(ctx, e.db)
	if err != nil {
		return err
	}
	if len(tables) > 0 {
		return ErrDatabaseNotEmpty
	}
	head, err := e.ForScratch(ctx)
	if err != nil {
		return err
	}
	// BaseFS is what to install first, not a base for the rules of the installs.
	run := append(slices.Clone(opts), BaseFS(nil), NoVerify(), NoLock(), sourceOrder())
	if base := newRunOptions(opts).base; base != nil {
		baseEng := &Engine{db: e.db, fsys: base, opts: head.opts}
		bp, err := baseEng.Load()
		switch {
		case errors.Is(err, ErrNoModules):
		case err != nil:
			return fmt.Errorf("base: %w", err)
		default:
			var present []string
			for _, m := range newRunOptions(opts).modules {
				if bp.Module(m) != nil {
					present = append(present, m)
				}
			}
			if len(present) > 0 || len(newRunOptions(opts).modules) == 0 {
				if _, err := baseEng.Install(ctx, append(run, Modules(present...))...); err != nil {
					return fmt.Errorf("install base: %w", err)
				}
			}
		}
	}
	if _, err := head.Install(ctx, run...); err != nil {
		return fmt.Errorf("install HEAD: %w", err)
	}

	return nil
}

// ForScratch returns the Engine with DumpConfig.DatabaseVar set to the current database
// of its connection: the schema refers to its own database through the variable, here a
// scratch database (which a dump turns back into the variable). InstallScratch, schema
// refresh and modhouse check install with it.
func (e *Engine) ForScratch(ctx context.Context) (*Engine, error) {
	opts := e.opts
	if v := opts.dump.DatabaseVar; v != "" {
		name, err := ddl.CurrentDatabase(ctx, e.db)
		if err != nil {
			return nil, err
		}
		opts.vars = overrideVar{VarSource: opts.vars, name: v, value: name}
	}

	return &Engine{db: e.db, fsys: e.fsys, opts: opts}, nil
}

// overrideVar defines one variable on top of a VarSource (which may be nil).
type overrideVar struct {
	VarSource

	name, value string
}

func (o overrideVar) LookupVar(name string) (string, bool) {
	if name == o.name {
		return o.value, true
	}
	if o.VarSource == nil {
		return "", false
	}

	return o.VarSource.LookupVar(name)
}
