package engine

import (
	"fmt"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// The codes of several errors (errcode).
const (
	codeAdoptRefused    = "adopt_refused"
	codeRefreshRefused  = "refresh_refused"
	codeRollbackRefused = "rollback_refused"
)

var (
	// ErrNoModules is returned when the modules fs.FS contains no modules.
	ErrNoModules = loader.ErrNoModules
	// ErrNilFS is returned by New when the modules fs.FS is nil.
	ErrNilFS = errcode.New("unexpected", "modhouse: modules fs.FS is nil")
	// ErrNoDatabase is returned by operations that need a database when the Engine
	// was created without one.
	ErrNoDatabase = errcode.New("unexpected", "no database connection")
	// ErrOutputModeOverride is returned by New when connection settings change
	// distributed_ddl_output_mode.
	ErrOutputModeOverride = state.ErrOutputModeOverride
	// ErrCommentOverride is returned by New when connection settings set log_comment: it
	// marks the statements of modhouse.
	ErrCommentOverride = state.ErrCommentOverride
	// ErrSet is returned for a file with a SET statement when rule no_set is off.
	ErrSet = sqlfile.ErrSet
	// ErrRollbackNotAllowed is returned by Rollback and Reapply without
	// WithAllowRollback(true).
	ErrRollbackNotAllowed = errcode.New(codeRollbackRefused,
		"rollback is not allowed on this environment (allow_rollback is false)")
	// ErrNotManaged is returned by Rollback and Reapply when there are no state tables.
	ErrNotManaged = errcode.New(codeRollbackRefused, "the database is not managed by modhouse (no state tables)")
	// ErrNothingToRollBack is returned by Rollback without a version when no migration
	// is applied.
	ErrNothingToRollBack = errcode.New(codeRollbackRefused, "no applied migration to roll back")
	// ErrReferenceCycle is returned when the references of schema objects form a cycle:
	// no order creates each after what it references.
	ErrReferenceCycle = errcode.New("graph_invalid", "the references of these objects form a cycle")
	// ErrNotFileName is returned by Dump for an object whose name cannot be the stem of a
	// file on every file system (docs/DESIGN.md, "Naming and files").
	ErrNotFileName = errcode.New("project_invalid", "object name cannot be a file name")
	// ErrFailedMeanwhile is returned under the lock for a migration another run failed on
	// while this run waited for the lock (run.meanwhile).
	ErrFailedMeanwhile = errcode.New("failed_meanwhile", "another run failed on a migration while this run "+
		"waited for the lock: not run again here; find out why it failed, then run again")
	// ErrLockLost cancels an operation whose lock was taken over.
	ErrLockLost = state.ErrLockLost
)

// LockTimeoutError is returned when the lock is still held after LockConfig.Timeout.
type LockTimeoutError = state.LockTimeoutError

// PendingDDLError is returned when distributed DDL of the database is unfinished after
// LockConfig.Timeout (docs/spec/STATE_TABLES.md, "Unknown outcome").
type PendingDDLError = state.PendingDDLError

// UnknownModuleError is returned when a selected module does not exist.
type UnknownModuleError struct {
	Name string
}

func (e *UnknownModuleError) Error() string { return fmt.Sprintf("unknown module %q", e.Name) }

// Code is the code of the error (errcode).
func (*UnknownModuleError) Code() string { return "usage" }

// ValidationError is returned by the operations that change the database when the
// project has project errors (the rules never stop them).
type ValidationError struct {
	Violations []Violation
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%d project error(s), nothing was changed", len(e.Violations))
}

// Code is the code of the error (errcode).
func (*ValidationError) Code() string { return "project_errors" }

// UnmanagedSchemaError is returned by Install when there are no state tables but
// objects of schema/ exist and auto-adopt is off.
type UnmanagedSchemaError struct {
	Objects []string
}

func (e *UnmanagedSchemaError) Error() string {
	return "the database has no modhouse state but schema objects exist (" + list(e.Objects) +
		"); take it over with adopt"
}

// Code is the code of the error (errcode).
func (*UnmanagedSchemaError) Code() string { return "unmanaged_schema" }

// OutOfOrderMigration is a pending migration older than the latest applied one.
type OutOfOrderMigration struct {
	Module string `json:"module"`
	Path   string `json:"path"`
	Latest int64  `json:"latest"`
}

// OutOfOrderError is returned by Install for out-of-order pending migrations unless
// AllowOutOfOrder.
type OutOfOrderError struct {
	Migrations []OutOfOrderMigration
}

func (e *OutOfOrderError) Error() string {
	parts := make([]string, len(e.Migrations))
	for i, m := range e.Migrations {
		parts[i] = fmt.Sprintf("%s (rename it to a version above %d)", m.Path, m.Latest)
	}

	return "pending migrations older than the latest applied one of their module: " + strings.Join(parts, ", ") +
		"; rename each file to a version above the latest applied one, e.g. the current UTC time " +
		"(or allow out of order on development databases)"
}

// Code is the code of the error (errcode).
func (*OutOfOrderError) Code() string { return "migration_order" }

// EditedMigrationError is returned by Install when applied migration files changed.
type EditedMigrationError struct {
	Paths []string
}

func (e *EditedMigrationError) Error() string {
	return "applied migrations were edited: " + list(e.Paths) +
		"; revert the change and add a new migration (or reapply where rollback is allowed)"
}

// Code is the code of the error (errcode).
func (*EditedMigrationError) Code() string { return "migration_edited" }

// PreconditionError is returned by Adopt when a precondition does not hold.
type PreconditionError struct {
	Name string
}

func (e *PreconditionError) Error() string {
	return "adopt precondition failed: " + e.Name
}

// Code is the code of the error (errcode).
func (*PreconditionError) Code() string { return codeAdoptRefused }

// MissingObjectsError is returned by Adopt when objects of schema/ do not exist.
type MissingObjectsError struct {
	Objects []string
}

func (e *MissingObjectsError) Error() string {
	return "cannot adopt, objects of schema/ are missing: " + list(e.Objects)
}

// Code is the code of the error (errcode).
func (*MissingObjectsError) Code() string { return codeAdoptRefused }

// PreviousError is returned by Adopt when the migrations the previous migrator applied
// (adopt.previous) do not fit the project: names no migration has as its alias, or a
// migration applied after one that is not.
type PreviousError struct {
	Unknown []string
	Module  string
	Gap     string // a migration the previous migrator applied
	Before  string // the earlier migration it did not apply
	// Partly is a migration with several aliases the previous migrator applied some of.
	Partly string
	// Unadopted: Module is not installed, the previous migrator applied migrations of
	// it, and auto-adopt is off.
	Unadopted bool
}

func (e *PreviousError) Error() string {
	if len(e.Unknown) > 0 {
		return "cannot adopt: the previous migrator applied migrations no migration of the project has as its " +
			"alias (-- +modhouse alias <name>): " + list(e.Unknown)
	}
	if e.Partly != "" {
		return fmt.Sprintf("cannot adopt module %s: the previous migrator applied some of the aliases of %s, "+
			"not all; it squashes them and cannot be executed in part", e.Module, e.Partly)
	}
	if e.Unadopted {
		return fmt.Sprintf("module %s is not installed but the previous migrator applied migrations of it: "+
			"take it over with adopt --module %s", e.Module, e.Module)
	}

	return fmt.Sprintf("cannot adopt module %s: the previous migrator applied %s but not the earlier %s; "+
		"apply it with the previous migrator or reorder the migrations", e.Module, e.Gap, e.Before)
}

// Code is the code of the error (errcode).
func (*PreviousError) Code() string { return codeAdoptRefused }

// NotAdoptableError is returned by Adopt for modules that are installed or have no
// schema/.
type NotAdoptableError struct {
	Installed []string
	NoSchema  []string
}

func (e *NotAdoptableError) Error() string {
	var parts []string
	if len(e.Installed) > 0 {
		parts = append(parts, "already installed: "+list(e.Installed))
	}
	if len(e.NoSchema) > 0 {
		parts = append(parts, "no schema/ to compare with: "+list(e.NoSchema))
	}

	return "cannot adopt modules (" + strings.Join(parts, "; ") + ")"
}

// Code is the code of the error (errcode).
func (*NotAdoptableError) Code() string { return codeAdoptRefused }

// UnchangedMigrationError is returned by Reapply for a migration whose statements did
// not change since it was applied: running its Down could lose data for nothing.
type UnchangedMigrationError struct {
	Path string
}

func (e *UnchangedMigrationError) Error() string {
	return "reapply " + e.Path + ": its statements did not change since it was applied (only comments, " +
		"whitespace or the markers): nothing to reapply, install accepts the file as it is"
}

// Code is the code of the error (errcode).
func (*UnchangedMigrationError) Code() string { return "migration_unchanged" }

// NotAppliedError is returned by Reapply for a version that is not applied.
type NotAppliedError struct {
	Version int64
	Module  string // set when the version is applied in another module than requested
}

func (e *NotAppliedError) Error() string {
	if e.Module != "" {
		return fmt.Sprintf("version %d is applied in module %q, not in the selected one", e.Version, e.Module)
	}

	return fmt.Sprintf("version %d is not applied", e.Version)
}

// Code is the code of the error (errcode).
func (*NotAppliedError) Code() string { return codeRollbackRefused }

// NoDownError is returned by Rollback and Reapply when an applied version has no Down
// section; nothing is executed.
type NoDownError struct {
	Versions []string // module/file
}

func (e *NoDownError) Error() string {
	return "no Down section in applied migrations: " + list(e.Versions)
}

// Code is the code of the error (errcode).
func (*NoDownError) Code() string { return "no_down" }

// MissingFileError is returned by Reapply when the migration file of the version does
// not exist.
type MissingFileError struct {
	Module  string
	Version int64
}

func (e *MissingFileError) Error() string {
	return fmt.Sprintf("module %q has no migration file of version %d", e.Module, e.Version)
}

// Code is the code of the error (errcode).
func (*MissingFileError) Code() string { return codeRollbackRefused }

// UnknownTargetError is returned by Plan and Install with To, and by Rollback, for a
// version that is no migration of the selected modules.
type UnknownTargetError struct {
	Version int64
}

func (e *UnknownTargetError) Error() string {
	return fmt.Sprintf("version %d is no migration of the selected modules", e.Version)
}

// Code is the code of the error (errcode).
func (*UnknownTargetError) Code() string { return "usage" }

// TargetError is returned by Plan and Install with To when the database cannot be
// brought to the target before any change: it is fresh, a selected module is not
// installed, or the module of the target is past it.
type TargetError struct {
	Version int64
	Fresh   bool
	// NotInstalled are the selected modules not installed; Installed the others.
	NotInstalled, Installed []string
	// Module is past the target: Latest, newer, is applied.
	Module string
	Latest int64
}

func (e *TargetError) Error() string {
	switch {
	case e.Fresh:
		return fmt.Sprintf("cannot install up to %d: the database is not managed by modhouse, and a first "+
			"install creates the last version of the schema", e.Version)
	case len(e.NotInstalled) > 0:
		msg := fmt.Sprintf("cannot install up to %d: modules not installed (%s), and installing a module "+
			"creates its last version", e.Version, list(e.NotInstalled))
		if len(e.Installed) > 0 {
			msg += "; select the installed ones: --module " + strings.Join(e.Installed, ",")
		}

		return msg
	}

	return fmt.Sprintf("cannot install up to %d: module %s is past it, %d is applied", e.Version, e.Module,
		e.Latest)
}

// Code is the code of the error (errcode).
func (*TargetError) Code() string { return "target_refused" }

func list(items []string) string { return strings.Join(items, ", ") }

// VerifyError is returned by Install and Adopt when the verification after applying
// finds missing or misplaced objects.
type VerifyError struct {
	Report *VerifyReport
}

func (e *VerifyError) Error() string {
	var parts []string
	for _, m := range e.Report.Modules {
		for _, o := range m.Missing {
			parts = append(parts, m.Name+"/"+o+" missing")
		}
		for _, o := range m.Misplaced {
			parts = append(parts, fmt.Sprintf("%s/%s %s", m.Name, o.Object, o))
		}
	}

	return "verify failed: " + list(parts)
}

// Code is the code of the error (errcode).
func (*VerifyError) Code() string { return "verify_failed" }

// SchemaLockError is returned by Adopt (wrapped: cannot adopt) and CheckSchemaLock when
// a module has no schema.lock or live objects differ from it.
type SchemaLockError struct {
	NoLock     []string // modules without schema.lock
	Mismatched []string // module/object
	// Diffs of the mismatched objects present in schema.lock: Source is the lock, Target
	// the live object (canonical DDL).
	Diffs []DDLDiff
	// Stale are the migrations a schema.lock does not include, module/path
	// (CheckSchemaLock).
	Stale []string
}

func (e *SchemaLockError) Error() string {
	var parts []string
	if len(e.NoLock) > 0 {
		parts = append(parts, "no schema.lock in "+list(e.NoLock)+" (generate it with `modhouse schema refresh`)")
	}
	if len(e.Mismatched) > 0 {
		parts = append(parts, "objects differ from schema.lock: "+list(e.Mismatched))
	}
	if len(e.Stale) > 0 {
		parts = append(parts, "migrations schema.lock does not include: "+list(e.Stale)+
			" (run `modhouse schema refresh`)")
	}
	var b strings.Builder
	b.WriteString(strings.Join(parts, "; "))
	for _, d := range e.Diffs {
		b.WriteString("\n" + d.Object + " (- schema.lock, + live):\n" + indent(d.Diff, "  "))
	}

	return b.String()
}

// Code is the code of the error (errcode).
func (*SchemaLockError) Code() string { return "schema_differs" }

// BootstrapOverError is returned by Install before any change when a module to
// bootstrap has objects that exist and differ from its schema.lock: the bootstrap
// would record its migrations without running them. Unknown are installed modules of
// the journal that have no files: one of them is likely the old name of the module.
type BootstrapOverError struct {
	Lock    *SchemaLockError
	Unknown []string
}

func (e *BootstrapOverError) Error() string {
	msg := "cannot bootstrap over existing objects: a bootstrap records the migrations without running them; " +
		e.Lock.Error()
	if len(e.Unknown) > 0 {
		msg += "\nthe journal has installed modules without files: " + list(e.Unknown) +
			"; a module renamed? Keep its name, or migrate the objects before the rename"
	}

	return msg
}

// Code is the code of the error (errcode).
func (*BootstrapOverError) Code() string { return "schema_differs" }

func (e *BootstrapOverError) Unwrap() error { return e.Lock }

// indent prefixes every line of s.
func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}

// GraphProblem is a reason why the object graph of a scratch install cannot be the
// order of a fresh install (docs/DESIGN.md, "Order"): a reference schema refresh cannot
// resolve, an edge the server sees and the scan does not, a failed probe, a cycle.
type GraphProblem struct {
	Object string `json:"object"`
	// File and Line locate a refused reference in the schema file of the object
	// (relative to the modules directory; Line 0: the object as a whole).
	File   string `json:"file,omitempty"`
	Line   int    `json:"line,omitempty"`
	Text   string `json:"text"`
	Advice string `json:"advice,omitempty"`
}

func (p GraphProblem) String() string {
	s := ddl.Problem{Object: p.Object, Text: p.Text, Advice: p.Advice}.String()
	switch {
	case p.File != "" && p.Line > 0:
		return fmt.Sprintf("%s:%d: %s", p.File, p.Line, s)
	case p.File != "":
		return p.File + ": " + s
	default:
		return s
	}
}

// GraphError is returned by RefreshSchemas when the object graph has problems.
type GraphError struct {
	Problems []GraphProblem
}

func (e *GraphError) Error() string {
	parts := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		parts[i] = "  " + p.String()
	}

	return "the object graph cannot order a fresh install:\n" + strings.Join(parts, "\n")
}

// Code is the code of the error (errcode).
func (*GraphError) Code() string { return "graph_invalid" }

// ErrDatabaseNotEmpty is returned by InstallScratch and RefreshSchema when the database
// has objects.
var ErrDatabaseNotEmpty = errcode.New("unexpected", "needs an empty scratch database")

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
	if p.Path == "" {
		return fmt.Sprintf("%s/%s: %s", p.Module, p.Object, p.Reason)
	}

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

// Code is the code of the error (errcode).
func (*ProvenanceError) Code() string { return codeRefreshRefused }

// ErrNoScratch is returned by RefreshSchemas when the Engine has no WithScratch for the
// proof.
var ErrNoScratch = errcode.New("unexpected", "schema refresh needs a second scratch database (WithScratch) "+
	"to prove the written schema")

// ProofError is returned by schema refresh when the written schema/, installed into a
// second scratch database, differs from the first one (a file that does not create what
// the history created), or when a schema.lock entry, its placeholders expanded, differs
// from its object. Nothing is written.
type ProofError struct {
	// Diffs are the objects whose DDL differs, as module/object when known.
	Diffs []DDLDiff `json:"diffs"`
	// Missing are the objects of the history the written schema does not create, Extra
	// those it creates and the history has not.
	Missing []string `json:"missing,omitempty"`
	Extra   []string `json:"extra,omitempty"`
	// Fires are the views that inserts into other tables fire.
	Fires []FiresDiff `json:"fires,omitempty"`
	// Edited maps an object whose file was kept as it is to the path of that file: when
	// it differs, the file was edited without a migration.
	Edited map[string]string `json:"-"`
}

// EditHint is the advice for a schema file that does not create what the migrations
// give: schema/ is written by schema refresh.
const EditHint = "edited without a migration? schema/ is written by schema refresh: change the object " +
	"with a migration and run schema refresh, or revert the edit"

func (e *ProofError) Error() string {
	parts := make([]string, 0, len(e.Diffs)+len(e.Missing)+len(e.Extra)+len(e.Fires))
	hint := func(object string) string {
		if p, ok := e.Edited[object]; ok {
			return "\n    " + p + " does not create what the migrations give: " + EditHint
		}

		return ""
	}
	for _, d := range e.Diffs {
		p := "  " + d.Object + " (- history, + written)\n" + indent(d.Diff, "    ")
		if ddl.NullableOnly(d.Source, d.Target) {
			p += "\n    " + ddl.NullableFact
		}
		parts = append(parts, p+hint(d.Object))
	}
	for _, o := range e.Missing {
		parts = append(parts, "  "+o+": created by the history, not by the written schema"+hint(o))
	}
	for _, o := range e.Extra {
		parts = append(parts, "  "+o+": created by the written schema, not by the history"+hint(o))
	}
	for _, f := range e.Fires {
		parts = append(parts, fmt.Sprintf("  %s: fires on %s in the history but on %s in the written schema%s",
			f.View, strings.Join(f.Source, ", "), strings.Join(f.Target, ", "), hint(f.View)))
	}

	return "the written schema does not reproduce the history:\n" + strings.Join(parts, "\n")
}

// Code is the code of the error (errcode).
func (*ProofError) Code() string { return codeRefreshRefused }

// add retains every difference. The object map qualifies known names for
// diagnostics; it must not filter unexpected objects or unrefreshed dependencies.
func (e *ProofError) add(diff *DiffReport, objects map[string]string) {
	name := func(n string) string {
		if o, ok := objects[n]; ok {
			return o
		}
		return n
	}
	for _, d := range diff.Different {
		d.Object = name(d.Object)
		e.Diffs = append(e.Diffs, d)
	}
	for _, n := range diff.OnlySource {
		e.Missing = append(e.Missing, name(n))
	}
	for _, n := range diff.OnlyTarget {
		e.Extra = append(e.Extra, name(n))
	}
	for _, f := range diff.Fires {
		f.View = name(f.View)
		e.Fires = append(e.Fires, f)
	}
}

func (e *ProofError) empty() bool {
	return len(e.Diffs)+len(e.Missing)+len(e.Extra)+len(e.Fires) == 0
}

// BaseRefError is returned by schema refresh when the schema at its base ref is not a
// base for the migrations of HEAD: it leaves out migrations of its own (schema.lock of
// the ref records an older one), or it includes migrations HEAD does not have. Nothing
// is installed.
type BaseRefError struct {
	Problems []string
}

func (e *BaseRefError) Error() string {
	return "the schema of the base ref is not a base for the migrations of HEAD:\n  " +
		strings.Join(e.Problems, "\n  ")
}

// Code is the code of the error (errcode).
func (*BaseRefError) Code() string { return codeRefreshRefused }

// UnmodeledError is returned by schema refresh, before anything is installed, for what
// it cannot write into schema/: a placeholder where it cannot write it back
// (sqlfile.Misplaced), a function created by a new migration (global, not an
// object of the database), and with --module a new migration of a module that is
// installed but not refreshed, or a statement that changes an object of such a module.
type UnmodeledError struct {
	Problems []string
}

func (e *UnmodeledError) Error() string {
	return "schema refresh cannot write these changes into schema/:\n  " + strings.Join(e.Problems, "\n  ")
}

// Code is the code of the error (errcode).
func (*UnmodeledError) Code() string { return codeRefreshRefused }

// ErrNoSchema is returned by RefreshSchemas when no module has schema files.
var ErrNoSchema = errcode.New("project_invalid", "no module has schema files")
