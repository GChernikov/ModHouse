package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/runner"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
	"github.com/gchernikov/modhouse/internal/state"
)

// run is one database operation: the loaded project, the selection, the facts of the
// server and the state store.
type run struct {
	e     *Engine
	ro    runOptions
	p     *Project
	order []string // selected modules with dependencies, in install order
	srv   *server.Info
	st    *state.Store
	objs  *objectSet // objects(), computed once

	prev     map[string]bool // previous(), read once
	prevRead bool

	first     state.Journal // of the first snapshot of the run (meanwhile)
	firstRead bool
	// journalWide: meanwhile looks at every module of the journal, not the selection
	// with its dependencies (rollback and reapply act on the modules of the journal and
	// on the dependents of the selection).
	journalWide bool
}

// validation tells begin whether to validate the selection first.
type validation bool

const (
	// validated: the run executes the files of the project.
	validated validation = true
	// unvalidated: the run only reads (status, verify, CheckSchemaLock) or executes
	// the applied content of the journal (Rollback).
	unvalidated validation = false
)

// begin loads the project, validates the selection (validated), reads the facts of the
// server and opens the state store.
func (e *Engine) begin(ctx context.Context, opts []RunOption, validate validation) (*run, error) {
	return e.beginScoped(ctx, opts, validate, nativeProject)
}

// projectScope separates model operations from native migration operations.
type projectScope bool

const (
	nativeProject  projectScope = false
	catalogProject projectScope = true
)

func (e *Engine) beginScoped(ctx context.Context, opts []RunOption, validate validation, scope projectScope,
) (*run, error) {
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	ro := newRunOptions(opts)
	p, err := loader.Load(e.fsys, loader.Options{
		RootName: e.opts.rootName, SkipMigrations: scope == catalogProject, SkipTests: scope == catalogProject,
	})
	if err != nil {
		return nil, err
	}
	rep, err := e.validate(p, ro, projectErrorsOnly)
	if err != nil {
		return nil, err
	}
	if validate == validated && !rep.OK() {
		return nil, &ValidationError{Violations: rep.Violations}
	}

	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return nil, err
	}
	srv.Replicated = e.opts.topology.Replicated
	if p := srv.Unsupported(); p != "" {
		return nil, &PreflightError{Problems: []server.Problem{p}}
	}
	if srv.Untested() {
		errcode.Warning(ctx, e.opts.logger, "server_untested", "ClickHouse release not tested by modhouse",
			"version", srv.Version, "tested", strings.Join(server.Tested, ", "))
	}
	for _, name := range rep.Modules {
		if m := p.Module(name); m.Lock != nil && server.OtherMajor(m.Lock.ServerVersion, srv.Version) {
			errcode.Warning(ctx, e.opts.logger, "lock_other_major",
				"schema.lock was written by another major version of ClickHouse: "+
					"its graph was proven there (run schema refresh on this version to prove it here)",
				"module", name, "lock", m.Lock.ServerVersion, "server", srv.Version)
		}
	}

	return &run{e: e, ro: ro, p: p, order: rep.Modules, srv: srv, st: state.New(e.db, e.stateConfig(srv))}, nil
}

func (e *Engine) stateConfig(srv *server.Info) state.Config {
	t := e.opts.topology

	return state.Config{
		Tables:       DefaultStateTables(),
		Database:     srv.Database,
		Cluster:      srv.Cluster,
		Replicated:   t.Replicated,
		DDLQueue:     t.DDLQueuePath,
		Engine:       t.Engine(),
		InsertQuorum: t.InsertQuorum,
		Settings:     t.Settings,
		AppliedBy:    e.opts.appliedBy,
		Run:          e.opts.runID,
		ToolVersion:  Version,
		Recorded:     e.opts.recorded(),
	}
}

// lookup returns the values of the variables (none without WithVars).
func (e *Engine) lookup() envsub.Lookup {
	if e.opts.vars == nil {
		return func(string) (string, bool) { return "", false }
	}

	return e.opts.vars.LookupVar
}

// prepare turns a raw file into the SQL its statements are executed from.
func (r *run) prepare(f *File) (string, error) {
	sql, err := sqlfile.Prepare(string(f.Content), r.e.lookup())
	if err != nil {
		return "", fmt.Errorf("%s: %w", f.Path, err)
	}
	if r.ro.checkSource {
		databaseVar := r.e.opts.dump.DatabaseVar
		database, _ := r.e.lookup()(databaseVar)
		if err := sqlfile.CheckRefreshExpansion(string(f.Content), sql, databaseVar, database); err != nil {
			return "", &UnmodeledError{Problems: []string{f.Path + ": " + err.Error()}}
		}
	}
	r.redactor().Add(string(f.Content), r.e.lookup())

	return sql, nil
}

// redactor returns the Redactor of the values substituted by the runs of the Engine.
func (r *run) redactor() *sqlfile.Redactor { return &r.e.redact }

// applySettings are set on every statement of user SQL where the server knows them,
// unless connection settings or a SET of the file say otherwise: an MV must not be
// created over a missing TO target or with a SELECT that does not match it.
var applySettings = map[string]string{"allow_materialized_view_with_bad_select": "0"}

func (r *run) runner() *runner.Runner {
	settings := maps.Clone(r.e.opts.ddlSettings)
	for k, v := range applySettings {
		if _, set := settings[k]; !set && r.srv.HasSetting(k) {
			settings[k] = v
		}
	}

	return &runner.Runner{
		DB: r.e.db, State: r.st, Settings: settings, Logger: r.e.opts.logger, Redact: r.redactor(),
	}
}

// snapshot is the state read from the database.
type snapshot struct {
	mode    Mode
	journal state.Journal
}

func (r *run) snapshot(ctx context.Context) (*snapshot, error) {
	versions, err := r.st.Exists(ctx)
	switch {
	case err != nil:
		return nil, err
	case !versions:
		return &snapshot{mode: ModeFresh}, r.meanwhile(nil)
	}
	s := &snapshot{mode: ModeManaged}
	if s.journal, err = r.st.Journal(ctx); err != nil {
		return nil, err
	}
	if err := r.meanwhile(s.journal); err != nil {
		return nil, err
	}

	return s, nil
}

// meanwhile keeps the journal of the first snapshot of the run (the plan before the
// lock) and refuses a later one (the plan under it) in which another run wrote a failed
// or unknown event as the latest of a version of the modules of the run (journalWide): this run waited
// for the lock of a run that failed, and does not run the migration again
// (docs/spec/STATE_TABLES.md, "Failed meanwhile"). Events are told apart by their run,
// action and time in the journal, not by the clock of this process.
func (r *run) meanwhile(j state.Journal) error {
	if !r.firstRead {
		r.first, r.firstRead = j, true

		return nil
	}
	modules := r.order
	if r.journalWide {
		modules = j.Modules()
	}
	var failed []string
	for _, name := range modules {
		before := r.first.Module(name)
		for v, e := range j.Module(name).Latest {
			if e.Action != state.Failed && e.Action != state.Unknown || e.RunID == r.e.opts.runID {
				continue
			}
			if b, ok := before.Latest[v]; ok && sameEvent(b, e) {
				continue
			}
			failed = append(failed, fmt.Sprintf("%s/%d: %s in run %s: %s", name, v, e.Action, e.RunID, e.Error))
		}
	}
	if len(failed) == 0 {
		return nil
	}
	slices.Sort(failed)

	return fmt.Errorf("%w\n  %s", ErrFailedMeanwhile, strings.Join(failed, "\n  "))
}

func sameEvent(a, b state.Event) bool {
	return a.RunID == b.RunID && a.Action == b.Action && a.EventAt.Equal(b.EventAt)
}

func (r *run) lockEnabled() bool { return !r.ro.noLock && !r.e.opts.lock.Off }

// locked runs fn under the lock of the database when it is enabled.
func (r *run) locked(ctx context.Context, fn func(ctx context.Context) error) error {
	if !r.lockEnabled() {
		return fn(ctx)
	}
	cfg := r.e.opts.lock
	if err := r.st.EnsureLockTable(ctx, cfg.KeeperPathPrefix); err != nil {
		return err
	}
	host, _ := os.Hostname()
	owner := fmt.Sprintf("%s:%d:%s", host, os.Getpid(), r.e.opts.runID)
	lctx, l, err := r.st.AcquireLock(ctx, owner, state.LockConfig{
		TTL: cfg.TTL, Timeout: cfg.Timeout, Logger: r.e.opts.logger,
	})
	if err != nil {
		return err
	}
	r.e.opts.logger.DebugContext(ctx, "lock acquired", "owner", owner)
	err = fn(lctx)
	if cause := context.Cause(lctx); errors.Is(cause, ErrLockLost) && !errors.Is(err, ErrLockLost) {
		err = errors.Join(err, cause)
	}
	// Bounded, also after a signal: the grace period of a pod is 30 s. A lock left behind
	// is taken over after its TTL; the work of the run is done, so it is a warning.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if rerr := l.Release(rctx); rerr != nil {
		errcode.Warning(ctx, r.e.opts.logger, "lock_release_failed", "the lock was not released: "+
			"the next run takes it over after its TTL", "ttl", cfg.TTL, "error", rerr)
	}

	return err
}

// releaseTimeout bounds the release of the lock.
const releaseTimeout = 10 * time.Second

// awaitDDL waits for unfinished distributed DDL of the database (cluster topology).
func (r *run) awaitDDL(ctx context.Context) error {
	if !r.e.opts.topology.IsCluster() {
		return nil
	}

	return r.st.AwaitDDL(ctx, r.e.opts.lock.Timeout, 0, r.e.opts.logger)
}

// NewRunID returns a new identifier of a run (WithRunID): 12 random hex digits.
func NewRunID() string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)

	return hex.EncodeToString(b[:])
}

// existingObjects returns, per module of modules, its schema objects (not skipped by
// tag) that exist and those that are missing, in this order.
func (r *run) existingObjects(ctx context.Context, modules []string) (map[string][]string, map[string][]string,
	error,
) {
	declared := make(map[string][]string)
	var all []string
	for _, name := range modules {
		declared[name] = r.objectNames(r.p.Module(name))
		all = append(all, declared[name]...)
	}
	found, err := state.ExistingTables(ctx, r.e.db, all)
	if err != nil {
		return nil, nil, err
	}
	existing := make(map[string][]string)
	missing := make(map[string][]string)
	for _, name := range modules {
		for _, obj := range declared[name] {
			if found[obj] {
				existing[name] = append(existing[name], obj)
			} else {
				missing[name] = append(missing[name], obj)
			}
		}
	}

	return existing, missing, nil
}
