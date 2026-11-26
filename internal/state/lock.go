package state

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// lockName is the key of the only lock row: one lock per database.
const lockName = "migrate"

// LockConfig configures AcquireLock.
type LockConfig struct {
	// TTL after which a lock without heartbeat may be taken over.
	TTL time.Duration
	// Timeout is how long to wait for a held lock.
	Timeout time.Duration
	// Poll is the interval between attempts; default 1s.
	Poll   time.Duration
	Logger *slog.Logger
}

// LockTimeoutError is returned when the lock is still held after the timeout.
type LockTimeoutError struct {
	Owner string
}

func (e *LockTimeoutError) Error() string {
	return "timed out waiting for the lock held by " + e.Owner
}

// Code is the code of the error (errcode).
func (*LockTimeoutError) Code() string { return "lock_conflict" }

// ErrLockLost is the cancellation cause of a Lock context when the lock row no longer
// belongs to the holder (for example after a stale takeover).
var ErrLockLost = errcode.New("lock_lost", "lock lost: the lock row was taken over by another run")

// ErrLockExpired is the cancellation cause of a Lock context when no heartbeat of the
// holder was confirmed for TTL: another run may have taken the lock over, so no further
// statement is sent (CheckLock).
var ErrLockExpired = fmt.Errorf("%w: no heartbeat confirmed within the lock TTL", ErrLockLost)

// EnsureLockTable creates the KeeperMap lock table.
func (s *Store) EnsureLockTable(ctx context.Context, keeperPathPrefix string) error {
	if s.everywhere(ctx, s.cfg.Tables.Lock) {
		return nil
	}
	q := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s%s
(
    name String,
    owner String,
    acquired_at DateTime64(3),
    heartbeat_at DateTime64(3)
)
ENGINE = KeeperMap(%s)
PRIMARY KEY name`, sqlfile.QuoteName(s.cfg.Tables.Lock), s.onCluster(),
		sqlfile.QuoteString(path.Join(keeperPathPrefix, s.cfg.Database)))
	if _, err := s.db.ExecContext(s.ddlContext(ctx), q); err != nil {
		return fmt.Errorf("create lock table %s (needs ClickHouse Keeper and keeper_map_path_prefix): %w",
			s.cfg.Tables.Lock, err)
	}

	return nil
}

// Lock is a held lock.
type Lock struct {
	s      *Store
	owner  string
	ttl    time.Duration
	ctx    context.Context //nolint:containedctx // the heartbeat runs in the operation's context
	cancel context.CancelCauseFunc
	stop   chan struct{}
	done   chan struct{}

	mu sync.Mutex
	// confirmed is when the last write of the row that was read back as the holder's
	// was sent: the row cannot be stale (taken over) before confirmed + ttl.
	confirmed time.Time
}

type lockKey struct{}

// CheckLock returns an error when ctx is the context of a Lock (AcquireLock) whose
// heartbeat was not confirmed for its TTL, and cancels the context with
// ErrLockExpired: the process may have been paused (GC, SIGSTOP, a suspended VM) past
// the TTL while another run took the lock over, and the heartbeat has not noticed yet.
// Called before every statement of user SQL and every write of the journal (a run that
// lost the lock writes nothing: another run holds the journal); a statement already
// sent is not fenced. A lock lost before (ErrLockLost) is returned as such.
func CheckLock(ctx context.Context) error {
	l, ok := ctx.Value(lockKey{}).(*Lock)
	if !ok {
		return nil
	}
	if cause := context.Cause(l.ctx); errors.Is(cause, ErrLockLost) { //nolint:contextcheck // the lock's own context
		return cause
	}
	if l.ttl <= 0 {
		return nil
	}
	l.mu.Lock()
	age := time.Since(l.confirmed)
	l.mu.Unlock()
	if age >= l.ttl {
		l.cancel(ErrLockExpired)

		return ErrLockExpired
	}

	return nil
}

func (l *Lock) confirm(at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.confirmed = at
}

// AcquireLock takes the lock (STATE_TABLES.md, "Protocol"): a strict-mode insert that
// fails while the row exists; a row whose heartbeat is older than TTL is deleted with
// compare-and-delete and the insert retried; otherwise wait up to Timeout. The returned
// context is derived from ctx and canceled with ErrLockLost when the lock is lost.
func (s *Store) AcquireLock(ctx context.Context, owner string, cfg LockConfig) (context.Context, *Lock, error) {
	if cfg.Poll <= 0 {
		cfg.Poll = time.Second
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	deadline := time.Now().Add(cfg.Timeout)
	lastOwner := ""
	for vanished := 0; ; {
		sent := time.Now()
		insertErr := s.insertLock(ctx, owner)
		if insertErr == nil {
			l := s.startLock(ctx, owner, cfg.TTL, sent, log)

			return l.ctx, l, nil
		}
		row, found, err := s.lockRow(ctx)
		if err != nil {
			return nil, nil, errors.Join(insertErr, err)
		}
		switch {
		case !found && rowExisted(insertErr):
			// Released between the insert and the read: contention, try again.
			if !time.Now().Before(deadline) {
				return nil, nil, &LockTimeoutError{Owner: cmp.Or(lastOwner, "another run")}
			}

			continue
		case !found:
			// The insert failed for another reason: KeeperMap is unusable.
			if vanished++; vanished > 3 {
				return nil, nil, fmt.Errorf("acquire lock: %w", insertErr)
			}

			continue
		case cfg.TTL > 0 && row.age > cfg.TTL:
			errcode.Warning(ctx, log, "lock_taken_over",
				"taking over stale lock", "owner", row.owner, "heartbeat_age", row.age)
			sent := time.Now()
			took, err := s.takeOver(ctx, row, owner)
			if err != nil {
				return nil, nil, err
			}
			if took {
				l := s.startLock(ctx, owner, cfg.TTL, sent, log)

				return l.ctx, l, nil
			}

			continue
		case !time.Now().Before(deadline):
			return nil, nil, &LockTimeoutError{Owner: row.owner}
		}
		if row.owner != lastOwner {
			log.InfoContext(ctx, "waiting for lock", "owner", row.owner, "timeout", cfg.Timeout)
			lastOwner = row.owner
		}
		if err := sleep(ctx, min(cfg.Poll, max(time.Until(deadline), 0))); err != nil {
			return nil, nil, err
		}
	}
}

// strict runs a statement on the lock table in KeeperMap's strict mode: an insert fails
// when the row exists, an ALTER UPDATE / DELETE when a row it read changed before its
// write (a version check), so that a takeover, a heartbeat and a release never write
// over the row of another holder (docs/research/SOURCE_INSIGHTS.md, A1).
func strict(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"keeper_map_strict_mode": 1}))
}

func (s *Store) insertLock(ctx context.Context, owner string) error {
	q := "INSERT INTO " + sqlfile.QuoteName(s.cfg.Tables.Lock) +
		" SETTINGS async_insert = 0 VALUES (?, ?, now64(3), now64(3))"
	_, err := s.db.ExecContext(strict(ctx), q, lockName, owner)

	return err
}

// rowExisted reports whether a strict insert into the lock table failed because the row
// existed (Keeper: "Node exists").
func rowExisted(err error) bool {
	ex, ok := chsql.Exception(err, chsql.KeeperException)

	return ok && strings.Contains(ex.Message, "Node exists")
}

type lockRow struct {
	owner     string
	heartbeat string // as text, for compare-and-delete
	age       time.Duration
}

func (s *Store) lockRow(ctx context.Context) (lockRow, bool, error) {
	q := "SELECT owner, toString(heartbeat_at), dateDiff('millisecond', heartbeat_at, now64(3)) FROM " +
		sqlfile.QuoteName(s.cfg.Tables.Lock) + " WHERE name = ?"
	var (
		r  lockRow
		ms int64
	)
	err := s.db.QueryRowContext(ctx, q, lockName).Scan(&r.owner, &r.heartbeat, &ms)
	if errors.Is(err, sql.ErrNoRows) {
		return lockRow{}, false, nil
	}
	if err != nil {
		return lockRow{}, false, fmt.Errorf("read lock: %w", err)
	}
	r.age = time.Duration(ms) * time.Millisecond

	return r, true, nil
}

// takeOver gives the stale row r to owner unless it changed, and reports whether owner
// holds the lock now. The row is updated in place, not deleted and inserted again: a
// row created again starts at the same Keeper version, so a contender that read the
// stale row could delete the new one with a matching version (seen on 25.5, where a
// strict DELETE is not fully atomic either). An update raises the version, so only one
// contender's update applies; the row read afterwards tells who won.
func (s *Store) takeOver(ctx context.Context, r lockRow, owner string) (bool, error) {
	q := "ALTER TABLE " + sqlfile.QuoteName(s.cfg.Tables.Lock) +
		" UPDATE owner = ?, acquired_at = now64(3), heartbeat_at = now64(3)" +
		" WHERE name = ? AND owner = ? AND toString(heartbeat_at) = ?"
	_, err := s.db.ExecContext(strict(ctx), q, owner, lockName, r.owner, r.heartbeat)
	now, found, rerr := s.lockRow(ctx)
	switch {
	case rerr != nil:
		return false, errors.Join(err, rerr)
	case found && now.owner == owner:
		return true, nil
	case err != nil && found && now == r:
		return false, fmt.Errorf("take over stale lock of %s: %w", r.owner, err)
	default:
		return false, nil // another run was first, or the row is gone: try again
	}
}

func (s *Store) startLock(ctx context.Context, owner string, ttl time.Duration, sent time.Time,
	log *slog.Logger,
) *Lock {
	lctx, cancel := context.WithCancelCause(ctx)
	l := &Lock{
		s: s, owner: owner, ttl: ttl, cancel: cancel, confirmed: sent,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	l.ctx = context.WithValue(lctx, lockKey{}, l)
	// A third of the TTL, so that a heartbeat is confirmed well within it (CheckLock).
	interval := max(ttl/3, 100*time.Millisecond)
	go l.heartbeat(interval, log) //nolint:contextcheck // runs in l.ctx, the context of the operation

	return l
}

// heartbeat refreshes heartbeat_at and checks that the row still belongs to the owner.
func (l *Lock) heartbeat(interval time.Duration, log *slog.Logger) {
	defer close(l.done)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-l.ctx.Done():
			return
		case <-t.C:
		}
		q := "ALTER TABLE " + sqlfile.QuoteName(l.s.cfg.Tables.Lock) +
			" UPDATE heartbeat_at = now64(3) WHERE name = ? AND owner = ?"
		sent := time.Now()
		_, herr := l.s.db.ExecContext(strict(l.ctx), q, lockName, l.owner)
		row, found, err := l.s.lockRow(l.ctx)
		switch {
		case l.ctx.Err() != nil:
			return // released, or the run ended
		case err == nil && (!found || row.owner != l.owner):
			log.ErrorContext(l.ctx, "lock lost", "owner", row.owner)
			l.cancel(ErrLockLost)

			return
		case herr != nil:
			errcode.Warning(l.ctx, log, "lock_heartbeat_failed", "lock heartbeat failed", "error", herr)
		case err == nil:
			l.confirm(sent)
		}
	}
}

// Release stops the heartbeat and deletes the own lock row, again until ctx ends (the
// server of the connection may be restarting: run.locked bounds it). The context of the
// lock is canceled first, so that a heartbeat waiting for Keeper does not hold the
// release.
func (l *Lock) Release(ctx context.Context) error {
	close(l.stop)
	l.cancel(context.Canceled)
	<-l.done
	q := "ALTER TABLE " + sqlfile.QuoteName(l.s.cfg.Tables.Lock) + " DELETE WHERE name = ? AND owner = ?"
	for {
		_, err := l.s.db.ExecContext(strict(ctx), q, lockName, l.owner)
		if err == nil {
			return nil
		}
		if row, found, rerr := l.s.lockRow(ctx); rerr == nil && (!found || row.owner != l.owner) {
			return nil // taken over meanwhile: nothing of ours to release
		}
		if serr := sleep(ctx, time.Second); serr != nil {
			return fmt.Errorf("release lock: %w", err)
		}
	}
}

// Unlock deletes the lock row unconditionally and returns the removed owner ("" when
// the lock was free or the table does not exist).
func (s *Store) Unlock(ctx context.Context) (string, error) {
	exists, err := ExistingTables(ctx, s.db, []string{s.cfg.Tables.Lock})
	if err != nil || !exists[s.cfg.Tables.Lock] {
		return "", err
	}
	row, found, err := s.lockRow(ctx)
	if err != nil || !found {
		return "", err
	}
	q := "ALTER TABLE " + sqlfile.QuoteName(s.cfg.Tables.Lock) + " DELETE WHERE name = ?"
	if _, err := s.db.ExecContext(ctx, q, lockName); err != nil {
		return "", fmt.Errorf("unlock: %w", err)
	}

	return row.owner, nil
}
