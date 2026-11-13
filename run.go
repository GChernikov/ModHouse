package modhouse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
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
	// redact hides the values of the variables of the prepared files (redactor()).
	redact *sqlfile.Redactor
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
	if e.db == nil {
		return nil, ErrNoDatabase
	}
	ro := newRunOptions(opts)
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	rep, err := e.validate(p, ro)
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
	if p := srv.Unsupported(); p != "" {
		return nil, &PreflightError{Problems: []server.Problem{p}}
	}
	if srv.Untested() {
		e.opts.logger.WarnContext(ctx, "ClickHouse release not tested by modhouse",
			"version", srv.Version, "tested", strings.Join(server.Tested, ", "))
	}
	for _, name := range rep.Modules {
		if m := p.Module(name); m.Lock != nil && server.OtherMajor(m.Lock.ServerVersion, srv.Version) {
			e.opts.logger.WarnContext(ctx, "schema.lock was written by another major version of ClickHouse: "+
				"its graph was proven there (run schema refresh on this version to prove it here)",
				"module", name, "lock", m.Lock.ServerVersion, "server", srv.Version)
		}
	}

	return &run{e: e, ro: ro, p: p, order: rep.Modules, srv: srv, st: state.New(e.db, e.stateConfig(srv))}, nil
}

func (e *Engine) stateConfig(srv *server.Info) state.Config {
	t := e.opts.topology

	return state.Config{
		Tables:       e.opts.tables,
		Database:     srv.Database,
		Cluster:      srv.Cluster,
		DDLQueue:     t.DDLQueuePath,
		Engine:       t.Engine(),
		InsertQuorum: t.InsertQuorum,
		Settings:     t.Settings,
		AppliedBy:    e.opts.appliedBy,
		ToolVersion:  Version,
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
	r.redactor().Add(string(f.Content), r.e.lookup())

	return sql, nil
}

// redactor returns the Redactor of the values substituted by the run.
func (r *run) redactor() *sqlfile.Redactor {
	if r.redact == nil {
		r.redact = &sqlfile.Redactor{}
	}

	return r.redact
}

// applySettings are set on every statement of user SQL where the server knows them,
// unless topology settings or a SET of the file say otherwise: an MV must not be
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
	mode        Mode
	journal     state.Journal
	repeatables map[state.RepeatableKey]string
}

func (r *run) snapshot(ctx context.Context) (*snapshot, error) {
	versions, repeatables, err := r.st.Exists(ctx)
	switch {
	case err != nil:
		return nil, err
	case !versions && !repeatables:
		return &snapshot{mode: ModeFresh, repeatables: map[state.RepeatableKey]string{}}, nil
	case !versions || !repeatables:
		return nil, &InconsistentStateError{Versions: versions, Repeatables: repeatables}
	}
	s := &snapshot{mode: ModeManaged}
	if s.journal, err = r.st.Journal(ctx); err != nil {
		return nil, err
	}
	if s.repeatables, err = r.st.Repeatables(ctx); err != nil {
		return nil, err
	}

	return s, nil
}

func (r *run) lockEnabled() bool {
	switch {
	case r.ro.noLock:
		return false
	case r.e.opts.lock.Mode == LockOn:
		return true
	case r.e.opts.lock.Mode == LockOff:
		return false
	default:
		return r.e.opts.topology.IsCluster()
	}
}

// locked runs fn under the Keeper lock when it is enabled, after waiting for
// unfinished distributed DDL of the database.
func (r *run) locked(ctx context.Context, fn func(ctx context.Context) error) error {
	if !r.lockEnabled() {
		return fn(ctx)
	}
	cfg := r.e.opts.lock
	if err := r.st.EnsureLockTable(ctx, cfg.KeeperPathPrefix); err != nil {
		return err
	}
	owner, err := lockOwner()
	if err != nil {
		return err
	}
	lctx, l, err := r.st.AcquireLock(ctx, owner, state.LockConfig{
		TTL: cfg.TTL, Timeout: cfg.Timeout, Logger: r.e.opts.logger,
	})
	if err != nil {
		return err
	}
	r.e.opts.logger.DebugContext(ctx, "lock acquired", "owner", owner)
	err = fn(lctx)
	if cause := context.Cause(lctx); errors.Is(cause, ErrLockLost) {
		err = errors.Join(err, cause)
	}

	return errors.Join(err, l.Release(context.WithoutCancel(ctx)))
}

// awaitDDL waits for unfinished distributed DDL of the database (cluster topology).
func (r *run) awaitDDL(ctx context.Context) error {
	if !r.e.opts.topology.IsCluster() {
		return nil
	}

	return r.st.AwaitDDL(ctx, r.e.opts.lock.Timeout, 0, r.e.opts.logger)
}

// lockOwner is host:pid:run_id.
func lockOwner() (string, error) {
	host, _ := os.Hostname()
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("lock owner: %w", err)
	}

	return fmt.Sprintf("%s:%d:%s", host, os.Getpid(), hex.EncodeToString(b[:])), nil
}

// existingObjects returns, per selected module, its schema objects (not skipped by tag)
// that exist and those that are missing, in this order.
func (r *run) existingObjects(ctx context.Context) (map[string][]string, map[string][]string, error) {
	declared := make(map[string][]string)
	var all []string
	for _, name := range r.order {
		declared[name] = r.objectNames(r.p.Module(name))
		all = append(all, declared[name]...)
	}
	found, err := state.ExistingTables(ctx, r.e.db, all)
	if err != nil {
		return nil, nil, err
	}
	existing := make(map[string][]string)
	missing := make(map[string][]string)
	for _, name := range r.order {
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
