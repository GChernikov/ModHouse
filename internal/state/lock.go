package state

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gchernikov/modhouse/internal/errcode"
)

// The lock of a database (STATE_TABLES.md, "modhouse_lock"): one run at a time. A cluster
// locks with a row of a KeeperMap table (lock_keeper.go), a single server, which has no
// Keeper by default, with generations of a table (lock_generations.go). The waiting, the
// heartbeat, the fencing of statements and the release are the same for both (this file).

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

// ErrLockLost is the cancellation cause of a Lock context when the lock no longer belongs
// to the holder (for example after a stale takeover).
var ErrLockLost = errcode.New("lock_lost", "lock lost: the lock was taken over by another run")

// ErrLockExpired is the cancellation cause of a Lock context when no heartbeat of the
// holder was confirmed for TTL: another run may have taken the lock over, so no further
// statement is sent (CheckLock).
var ErrLockExpired = fmt.Errorf("%w: no heartbeat confirmed within the lock TTL", ErrLockLost)

// held is a lock taken by one of the mechanisms.
type held interface {
	// beat refreshes the heartbeat and reads the lock back: mine reports that it is still
	// the holder's, by names the holder when it is not ("" for none). werr is the error of
	// the write; err, of the read, leaves mine unknown.
	beat(ctx context.Context) (mine bool, by string, werr, err error)
	// release frees the lock once; nil also when it is no longer the holder's.
	release(ctx context.Context) error
}

// AcquireLock takes the lock of the database for owner (STATE_TABLES.md, "Protocol"): a
// KeeperMap row in cluster topology, a generation of the lock table on a single server.
// It waits up to Timeout for a held lock and takes over one without heartbeat for TTL.
// The returned context is derived from ctx and canceled with ErrLockLost when the lock is
// lost.
func (s *Store) AcquireLock(ctx context.Context, owner string, cfg LockConfig) (context.Context, *Lock, error) {
	if cfg.Poll <= 0 {
		cfg.Poll = time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	w := &waiter{cfg: cfg, deadline: time.Now().Add(cfg.Timeout)}
	acquire := s.acquireGeneration
	if s.cluster() {
		acquire = s.acquireKeeper
	}
	h, sent, err := acquire(ctx, owner, w)
	if err != nil {
		return nil, nil, err
	}
	l := s.startLock(ctx, h, cfg.TTL, sent, cfg.Logger)

	return l.ctx, l, nil
}

// waiter is the waiting of AcquireLock for a held lock.
type waiter struct {
	cfg       LockConfig
	deadline  time.Time
	lastOwner string
}

// expired reports whether the timeout is over.
func (w *waiter) expired() bool { return !time.Now().Before(w.deadline) }

// timeout is the error of a lock still held by owner after the timeout.
func (w *waiter) timeout(owner string) error {
	if owner == "" {
		owner = w.lastOwner
	}
	if owner == "" {
		owner = "another run"
	}

	return &LockTimeoutError{Owner: owner}
}

// wait waits for the lock held by owner: LockTimeoutError after the timeout, otherwise
// one poll.
func (w *waiter) wait(ctx context.Context, owner string) error {
	if w.expired() {
		return w.timeout(owner)
	}
	if owner != w.lastOwner {
		w.cfg.Logger.InfoContext(ctx, "waiting for lock", "owner", owner, "timeout", w.cfg.Timeout)
		w.lastOwner = owner
	}

	return sleep(ctx, min(w.cfg.Poll, max(time.Until(w.deadline), 0)))
}

// takingOver warns that the lock of owner, without heartbeat for age, is taken over.
func (w *waiter) takingOver(ctx context.Context, owner string, age time.Duration) {
	errcode.Warning(ctx, w.cfg.Logger, "lock_taken_over", "taking over stale lock",
		"owner", owner, "heartbeat_age", age)
}

// stale reports whether a lock without heartbeat for age may be taken over.
func (w *waiter) stale(age time.Duration) bool { return w.cfg.TTL > 0 && age > w.cfg.TTL }

// Lock is a held lock.
type Lock struct {
	h      held
	ttl    time.Duration
	ctx    context.Context //nolint:containedctx // the heartbeat runs in the operation's context
	cancel context.CancelCauseFunc
	stop   chan struct{}
	done   chan struct{}

	mu sync.Mutex
	// confirmed is when the last heartbeat that was read back as the holder's was sent:
	// the lock cannot be stale (taken over) before confirmed + ttl.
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

// startLock starts the heartbeat of a lock taken at sent (the time its taking was sent).
func (s *Store) startLock(ctx context.Context, h held, ttl time.Duration, sent time.Time, log *slog.Logger) *Lock {
	lctx, cancel := context.WithCancelCause(ctx)
	l := &Lock{
		h: h, ttl: ttl, cancel: cancel, confirmed: sent,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	l.ctx = context.WithValue(lctx, lockKey{}, l)
	// A third of the TTL, so that a heartbeat is confirmed well within it (CheckLock).
	interval := max(ttl/3, 100*time.Millisecond)
	go l.heartbeat(interval, log)

	return l
}

// heartbeat refreshes the lock and checks that it still belongs to the holder.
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
		sent := time.Now()
		mine, by, werr, err := l.h.beat(l.ctx)
		switch {
		case l.ctx.Err() != nil:
			return // released, or the run ended
		case err == nil && !mine:
			log.ErrorContext(l.ctx, "lock lost", "owner", by)
			l.cancel(ErrLockLost)

			return
		case werr != nil:
			errcode.Warning(l.ctx, log, "lock_heartbeat_failed", "lock heartbeat failed", "error", werr)
		case err == nil:
			l.confirm(sent)
		}
	}
}

// Release stops the heartbeat and frees the lock, again until ctx ends (the server of
// the connection may be restarting: run.locked bounds it). The context of the lock is
// canceled first, so that a heartbeat waiting for the server does not hold the release.
func (l *Lock) Release(ctx context.Context) error {
	close(l.stop)
	l.cancel(context.Canceled)
	<-l.done
	for {
		err := l.h.release(ctx)
		if err == nil {
			return nil
		}
		if serr := sleep(ctx, time.Second); serr != nil {
			return fmt.Errorf("release lock: %w", err)
		}
	}
}
