package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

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
	Poll time.Duration
	// KeeperPathPrefix is the KeeperMap root; the table uses <prefix>/<database>.
	KeeperPathPrefix string
	Logger           *slog.Logger
}

// LockTimeoutError is returned when the lock is still held after the timeout.
type LockTimeoutError struct {
	Owner string
}

func (e *LockTimeoutError) Error() string {
	return "timed out waiting for the lock held by " + e.Owner
}

// ErrLockLost is the cancellation cause of a Lock context when the lock row no longer
// belongs to the holder (for example after a stale takeover).
var ErrLockLost = errors.New("lock lost: the lock row was taken over by another run")

// EnsureLockTable creates the KeeperMap lock table.
func (s *Store) EnsureLockTable(ctx context.Context, keeperPathPrefix string) error {
	var db string
	if err := s.db.QueryRowContext(ctx, "SELECT currentDatabase()").Scan(&db); err != nil {
		return fmt.Errorf("current database: %w", err)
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
		sqlfile.QuoteString(path.Join(keeperPathPrefix, db)))
	if s.everywhere(ctx, s.cfg.Tables.Lock) {
		return nil
	}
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
	ctx    context.Context //nolint:containedctx // the heartbeat runs in the operation's context
	cancel context.CancelCauseFunc
	stop   chan struct{}
	done   chan struct{}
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
		insertErr := s.insertLock(ctx, owner)
		if insertErr == nil {
			l := s.startLock(ctx, owner, cfg.TTL, log)

			return l.ctx, l, nil
		}
		row, found, err := s.lockRow(ctx)
		if err != nil {
			return nil, nil, errors.Join(insertErr, err)
		}
		switch {
		case !found && rowExisted(insertErr) && time.Now().Before(deadline):
			continue // released between the insert and the read: contention, try again
		case !found:
			// The insert failed for another reason: KeeperMap is unusable.
			if vanished++; vanished > 3 {
				return nil, nil, fmt.Errorf("acquire lock: %w", insertErr)
			}

			continue
		case cfg.TTL > 0 && row.age > cfg.TTL:
			log.WarnContext(ctx, "taking over stale lock", "owner", row.owner, "heartbeat_age", row.age)
			took, err := s.takeOver(ctx, row, owner)
			if err != nil {
				return nil, nil, err
			}
			if took {
				l := s.startLock(ctx, owner, cfg.TTL, log)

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
		select {
		case <-ctx.Done():
			return nil, nil, context.Cause(ctx)
		case <-time.After(min(cfg.Poll, max(time.Until(deadline), 0))):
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
	var ex *clickhouse.Exception

	return errors.As(err, &ex) && ex.Code == codeKeeperException && strings.Contains(ex.Message, "Node exists")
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

func (s *Store) startLock(ctx context.Context, owner string, ttl time.Duration, log *slog.Logger) *Lock {
	lctx, cancel := context.WithCancelCause(ctx)
	l := &Lock{s: s, owner: owner, ctx: lctx, cancel: cancel, stop: make(chan struct{}), done: make(chan struct{})}
	interval := max(ttl/3, time.Second)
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
		_, herr := l.s.db.ExecContext(strict(l.ctx), q, lockName, l.owner)
		row, found, err := l.s.lockRow(l.ctx)
		switch {
		case err == nil && (!found || row.owner != l.owner):
			log.ErrorContext(l.ctx, "lock lost", "owner", row.owner)
			l.cancel(ErrLockLost)

			return
		case herr != nil:
			log.WarnContext(l.ctx, "lock heartbeat failed", "error", herr)
		}
	}
}

// Release stops the heartbeat and deletes the own lock row.
func (l *Lock) Release(ctx context.Context) error {
	close(l.stop)
	<-l.done
	defer l.cancel(context.Canceled)
	q := "ALTER TABLE " + sqlfile.QuoteName(l.s.cfg.Tables.Lock) + " DELETE WHERE name = ? AND owner = ?"
	if _, err := l.s.db.ExecContext(strict(ctx), q, lockName, l.owner); err != nil {
		if row, found, rerr := l.s.lockRow(ctx); rerr == nil && (!found || row.owner != l.owner) {
			return nil // taken over meanwhile: nothing of ours to release
		}

		return fmt.Errorf("release lock: %w", err)
	}

	return nil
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
