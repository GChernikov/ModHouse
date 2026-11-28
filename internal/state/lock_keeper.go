package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The lock of a cluster: a row of a KeeperMap table (STATE_TABLES.md, "Cluster").

// lockName is the key of the only lock row: one lock per database.
const lockName = "migrate"

// EnsureLockTable creates the KeeperMap lock table in cluster topology; a single server
// creates the tables of its lock as it takes it.
func (s *Store) EnsureLockTable(ctx context.Context, keeperPathPrefix string) error {
	if !s.cluster() || s.everywhere(ctx, s.cfg.Tables.Lock) {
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

// acquireKeeper takes the KeeperMap lock: a strict-mode insert that fails while the row
// exists; a row whose heartbeat is older than TTL is taken over in place; otherwise it
// waits. It returns the lock and when its taking was sent.
func (s *Store) acquireKeeper(ctx context.Context, owner string, w *waiter) (held, time.Time, error) {
	for vanished := 0; ; {
		sent := time.Now()
		insertErr := s.insertLock(ctx, owner)
		if insertErr == nil {
			return &keeperLock{s: s, owner: owner}, sent, nil
		}
		row, found, err := s.lockRow(ctx)
		if err != nil {
			return nil, time.Time{}, errors.Join(insertErr, err)
		}
		switch {
		case !found && rowExisted(insertErr):
			// Released between the insert and the read: contention, try again.
			if w.expired() {
				return nil, time.Time{}, w.timeout("")
			}

			continue
		case !found:
			// The insert failed for another reason: KeeperMap is unusable.
			if vanished++; vanished > 3 {
				return nil, time.Time{}, fmt.Errorf("acquire lock: %w", insertErr)
			}

			continue
		case w.stale(row.age):
			if h, sent, err := s.takeOverKeeper(ctx, row, owner, w); h != nil || err != nil {
				return h, sent, err
			}

			continue
		}
		if err := w.wait(ctx, row.owner); err != nil {
			return nil, time.Time{}, err
		}
	}
}

// takeOverKeeper takes the stale row r over for owner: the lock and when its taking was
// sent when owner won, nil when another run was first.
func (s *Store) takeOverKeeper(ctx context.Context, r lockRow, owner string, w *waiter) (held, time.Time, error) {
	w.takingOver(ctx, r.owner, r.age)
	sent := time.Now()
	took, err := s.takeOver(ctx, r, owner)
	if err != nil || !took {
		return nil, time.Time{}, err
	}

	return &keeperLock{s: s, owner: owner}, sent, nil
}

// strict runs a statement on the lock table in KeeperMap's strict mode: an insert fails
// when the row exists, an ALTER UPDATE / DELETE when a row it read changed before its
// write (a version check), so that a takeover, a heartbeat and a release never write
// over the row of another holder (docs/research/SERVER_FACTS.md, A1).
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

// keeperLock is the KeeperMap row held by owner.
type keeperLock struct {
	s     *Store
	owner string
}

// beat refreshes heartbeat_at of the own row and reads the row back.
func (k *keeperLock) beat(ctx context.Context) (bool, string, error, error) {
	q := "ALTER TABLE " + sqlfile.QuoteName(k.s.cfg.Tables.Lock) +
		" UPDATE heartbeat_at = now64(3) WHERE name = ? AND owner = ?"
	_, werr := k.s.db.ExecContext(strict(ctx), q, lockName, k.owner)
	row, found, err := k.s.lockRow(ctx)

	return found && row.owner == k.owner, row.owner, werr, err
}

// release deletes the own row.
func (k *keeperLock) release(ctx context.Context) error {
	q := "ALTER TABLE " + sqlfile.QuoteName(k.s.cfg.Tables.Lock) + " DELETE WHERE name = ? AND owner = ?"
	_, err := k.s.db.ExecContext(strict(ctx), q, lockName, k.owner)
	if err == nil {
		return nil
	}
	if row, found, rerr := k.s.lockRow(ctx); rerr == nil && (!found || row.owner != k.owner) {
		return nil // taken over meanwhile: nothing of ours to release
	}

	return err
}
