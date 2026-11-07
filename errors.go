package modhouse

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

var (
	// ErrNoModules is returned when the modules fs.FS contains no modules.
	ErrNoModules = loader.ErrNoModules
	// ErrNilFS is returned by New when the modules fs.FS is nil.
	ErrNilFS = errors.New("modhouse: modules fs.FS is nil")
	// ErrNoDatabase is returned by operations that need a database when the Engine
	// was created without one.
	ErrNoDatabase = errors.New("no database connection")
	// ErrOutputModeOverride is returned by New when topology settings change
	// distributed_ddl_output_mode.
	ErrOutputModeOverride = state.ErrOutputModeOverride
	// ErrCommentOverride is returned by New when topology settings set log_comment: it
	// marks the statements of modhouse.
	ErrCommentOverride = state.ErrCommentOverride
	// ErrSet is returned for a file with a SET statement when rule no_set is off.
	ErrSet = sqlfile.ErrSet
	// ErrRollbackNotAllowed is returned by Rollback and Reapply without
	// WithAllowRollback(true).
	ErrRollbackNotAllowed = errors.New("rollback is not allowed on this environment (allow_rollback is false)")
	// ErrNotManaged is returned by Rollback and Reapply when there are no state tables.
	ErrNotManaged = errors.New("the database is not managed by modhouse (no state tables)")
	// ErrNothingToRollBack is returned by Rollback without a version when no migration
	// is applied.
	ErrNothingToRollBack = errors.New("no applied migration to roll back")
	// ErrInvalidVarName is returned by New for a dump.vars name that is not
	// ^[A-Z][A-Z0-9_]*$.
	ErrInvalidVarName = errors.New("invalid variable name")
	// ErrEmptyDumpVar is returned by Dump when a variable of dump.vars is empty or
	// undefined: its placeholder could not be written back.
	ErrEmptyDumpVar = errors.New("dump.vars must have non-empty values for the dump")
	// ErrAmbiguousVars is returned by Dump when variables of dump.vars have the same
	// value: the dump cannot tell which placeholder to write.
	ErrAmbiguousVars = errors.New("dump.vars have the same value; give them distinct values for the dump")
	// ErrReferenceCycle is returned when the references of schema objects form a cycle:
	// no order creates each after what it references.
	ErrReferenceCycle = errors.New("the references of these objects form a cycle")
	// ErrNotFileName is returned by Dump for an object whose name cannot be the stem of a
	// file on every file system (docs/DESIGN.md, "Naming and files").
	ErrNotFileName = errors.New("object name cannot be a file name")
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

// IsFinding reports whether err is a finding (CLI exit code 2) rather than an error:
// validation violations, unmanaged schema, out-of-order or edited migrations, failed
// adopt preconditions, missing objects on adopt, versions without Down.
func IsFinding(err error) bool {
	var f interface{ finding() }

	return errors.As(err, &f)
}

// ValidationError is returned by operations that validate first when there are
// violations.
type ValidationError struct {
	Violations []Violation
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("validation failed: %d violation(s)", len(e.Violations))
}

func (*ValidationError) finding() {}

// InconsistentStateError is returned when only one of the versions and repeatables
// tables exists.
type InconsistentStateError struct {
	Versions, Repeatables bool
}

func (e *InconsistentStateError) Error() string {
	return fmt.Sprintf("inconsistent state: versions table exists=%t, repeatables table exists=%t",
		e.Versions, e.Repeatables)
}

// UnmanagedSchemaError is returned by Install when there are no state tables but
// objects of schema/ exist and auto-adopt is off.
type UnmanagedSchemaError struct {
	Objects []string
}

func (e *UnmanagedSchemaError) Error() string {
	return "the database has no modhouse state but schema objects exist (" + list(e.Objects) +
		"); take it over with adopt"
}

func (*UnmanagedSchemaError) finding() {}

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
		parts[i] = fmt.Sprintf("%s (latest applied %d)", m.Path, m.Latest)
	}

	return "pending migrations older than the latest applied one of their module: " + strings.Join(parts, ", ") +
		"; rename them with `modhouse migration rebase` (or allow out of order on development databases)"
}

func (*OutOfOrderError) finding() {}

// EditedMigrationError is returned by Install when applied migration files changed.
type EditedMigrationError struct {
	Paths []string
}

func (e *EditedMigrationError) Error() string {
	return "applied migrations were edited: " + list(e.Paths) +
		"; revert the change and add a new migration (or reapply where rollback is allowed)"
}

func (*EditedMigrationError) finding() {}

// PreconditionError is returned by Adopt when a precondition does not hold.
type PreconditionError struct {
	Name string
}

func (e *PreconditionError) Error() string {
	return "adopt precondition failed: " + e.Name
}

func (*PreconditionError) finding() {}

// MissingObjectsError is returned by Adopt when objects of schema/ do not exist.
type MissingObjectsError struct {
	Objects []string
}

func (e *MissingObjectsError) Error() string {
	return "cannot adopt, objects of schema/ are missing: " + list(e.Objects)
}

func (*MissingObjectsError) finding() {}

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

// NotAppliedError is returned by Rollback and Reapply for a version that is not
// applied.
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

// NoDownError is returned by Rollback and Reapply when an applied version has no Down
// section; nothing is executed.
type NoDownError struct {
	Versions []string // module/file
}

func (e *NoDownError) Error() string {
	return "no Down section in applied migrations: " + list(e.Versions)
}

func (*NoDownError) finding() {}

// MissingFileError is returned by Reapply when the migration file of the version does
// not exist.
type MissingFileError struct {
	Module  string
	Version int64
}

func (e *MissingFileError) Error() string {
	return fmt.Sprintf("module %q has no migration file of version %d", e.Module, e.Version)
}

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

func (*VerifyError) finding() {}

// SchemaLockError is returned by Adopt when a module has no schema.lock or live objects
// differ from it.
type SchemaLockError struct {
	NoLock     []string // modules without schema.lock
	Mismatched []string // module/object
	// Diffs of the mismatched objects present in schema.lock: Source is the lock, Target
	// the live object (canonical DDL).
	Diffs []DDLDiff
}

func (e *SchemaLockError) Error() string {
	var parts []string
	if len(e.NoLock) > 0 {
		parts = append(parts, "no schema.lock in "+list(e.NoLock)+" (generate it with `modhouse schema refresh`)")
	}
	if len(e.Mismatched) > 0 {
		parts = append(parts, "objects differ from schema.lock: "+list(e.Mismatched))
	}
	var b strings.Builder
	b.WriteString("cannot adopt: " + strings.Join(parts, "; "))
	for _, d := range e.Diffs {
		b.WriteString("\n" + d.Object + " (- schema.lock, + live):\n" + indent(d.Diff, "  "))
	}

	return b.String()
}

func (*SchemaLockError) finding() {}

// indent prefixes every line of s.
func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(s, "\n", "\n"+prefix)
}
