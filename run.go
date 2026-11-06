package modhouse

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/goose"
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
}

// begin loads the project, validates the selection (when validate is true), reads the
// facts of the server and opens the state store.
func (e *Engine) begin(ctx context.Context, opts []RunOption, validate bool) (*run, error) {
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
	if validate && !rep.OK() {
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
		Tables: state.Tables{
			Versions: e.opts.tables.Versions, Repeatables: e.opts.tables.Repeatables, Lock: e.opts.tables.Lock,
		},
		Database:     srv.Database,
		Cluster:      srv.Cluster,
		Engine:       t.Engine(),
		InsertQuorum: t.InsertQuorum,
		Settings:     t.Settings,
		AppliedBy:    e.opts.appliedBy,
		ToolVersion:  Version,
	}
}

func (r *run) lookup() envsub.Lookup {
	if r.e.opts.vars == nil {
		return nil
	}

	return r.e.opts.vars.LookupVar
}

// prepare turns a raw file into the SQL given to goose.
func (r *run) prepare(f *File) (string, error) {
	sql, err := sqlfile.Prepare(string(f.Content), r.lookup())
	if err != nil {
		return "", fmt.Errorf("%s: %w", f.Path, err)
	}

	return sql, nil
}

// applySettings are set on every statement of user SQL where the server knows them,
// unless topology settings or a SET of the file say otherwise: an MV must not be
// created over a missing TO target or with a SELECT that does not match it.
var applySettings = map[string]string{"allow_materialized_view_with_bad_select": "0"}

func (r *run) runner() *goose.Runner {
	// Validated in New.
	settings, _ := state.DDLSettings(r.e.opts.topology.IsCluster(), r.e.opts.topology.Settings)
	for k, v := range applySettings {
		if _, set := settings[k]; !set && r.srv.HasSetting(k) {
			settings[k] = v
		}
	}

	return &goose.Runner{DB: r.e.db, State: r.st, Settings: settings, Database: r.srv.Database, Logger: r.e.opts.logger}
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
		TTL: cfg.TTL, Timeout: cfg.Timeout, KeeperPathPrefix: cfg.KeeperPathPrefix, Logger: r.e.opts.logger,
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

// skipped reports whether a phase is skipped by SkipTags.
func (r *run) skipped(phase string) bool {
	p, ok := r.phase(phase)

	return ok && slices.ContainsFunc(r.ro.skipTags, p.HasTag)
}

// objectNames returns the names of schemaObjects.
func (r *run) objectNames(m *Module) []string {
	objs := r.schemaObjects(m)
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.name
	}

	return out
}

// existingObjects returns, per selected module, which of its schema objects exist.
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
