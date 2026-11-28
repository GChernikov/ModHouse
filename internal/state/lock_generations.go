package state

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The lock of a single server (STATE_TABLES.md, "Single server"): a single server has
// no Keeper by default, so KeeperMap cannot be created there, but a CREATE TABLE without
// IF NOT EXISTS has exactly one winner. The lock is a generation of the lock table,
// <lock>_g<N>: taking it is creating the next generation, its owner in the comment of
// the table (written with the table), its heartbeats and its release rows of it. The
// newest generation is the lock; it is held while it is not released and its last
// heartbeat is younger than the TTL. The newest generation is never dropped (a release
// only marks it), so the numbers only grow: a run that read the generations long ago and
// creates a number another run has already passed finds a newer one when it reads them
// again, and gives up. The winner of a generation drops the older ones; a holder whose
// generation is no longer the newest has lost the lock.

// generation is a table of the lock as system.tables lists it.
type generation struct {
	n     uint64
	name  string
	owner string
	// age is the time since its creation (metadata_modification_time, whole seconds:
	// counted from the next second, so that it never looks older than it is).
	age time.Duration
}

// generations lists the generations of the lock, oldest first.
func (s *Store) generations(ctx context.Context) ([]generation, error) {
	q := `SELECT name, comment, dateDiff('millisecond', metadata_modification_time + INTERVAL 1 SECOND, now64(3))
FROM system.tables WHERE database = currentDatabase() AND startsWith(name, ?)`
	rows, err := s.db.QueryContext(ctx, q, s.cfg.Tables.Lock+generationInfix)
	if err != nil {
		return nil, fmt.Errorf("read the lock: %w", err)
	}
	defer rows.Close()
	var out []generation
	for rows.Next() {
		var (
			g  generation
			ms int64
		)
		if err := rows.Scan(&g.name, &g.owner, &ms); err != nil {
			return nil, fmt.Errorf("read the lock: %w", err)
		}
		var ok bool
		if g.n, ok = s.cfg.Tables.LockGeneration(g.name); ok {
			g.age = time.Duration(ms) * time.Millisecond
			out = append(out, g)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the lock: %w", err)
	}
	slices.SortFunc(out, func(a, b generation) int { return cmp.Compare(a.n, b.n) })

	return out, nil
}

// generationState is what the rows of a generation say.
type generationState struct {
	released bool
	// age is the time since its last heartbeat, or since its creation without one.
	age time.Duration
}

// state reads the rows of g; found is false when it was dropped meanwhile.
func (s *Store) state(ctx context.Context, g generation) (generationState, bool, error) {
	q := "SELECT count(), max(released), dateDiff('millisecond', max(at), now64(3)) FROM " + sqlfile.QuoteName(g.name)
	var (
		n        uint64
		released uint8
		ms       int64
	)
	err := s.db.QueryRowContext(ctx, q).Scan(&n, &released, &ms)
	switch {
	case chsql.Is(err, chsql.UnknownTable):
		return generationState{}, false, nil
	case err != nil:
		return generationState{}, false, fmt.Errorf("read the lock %s: %w", g.name, err)
	case n == 0:
		return generationState{age: g.age}, true, nil
	default:
		return generationState{released: released != 0, age: time.Duration(ms) * time.Millisecond}, true, nil
	}
}

// acquireGeneration takes the lock of a single server: it creates the generation after
// the newest one when the newest is released or stale, or when there is none; otherwise
// it waits. It returns the lock and when its taking was sent.
func (s *Store) acquireGeneration(ctx context.Context, owner string, w *waiter) (held, time.Time, error) {
	for {
		gens, err := s.generations(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		next, err := s.nextGeneration(ctx, gens, w)
		if err != nil {
			return nil, time.Time{}, err
		}
		if next == 0 {
			continue // waited: read the generations again
		}
		sent := time.Now()
		g := &generationLock{s: s, n: next, name: s.cfg.Tables.lockGenerationName(next), owner: owner}
		if err := g.create(ctx); chsql.Is(err, chsql.TableAlreadyExists) {
			continue // another run was first
		} else if err != nil {
			return nil, time.Time{}, err
		}
		mine, _, err := g.newest(ctx)
		if err != nil {
			return nil, time.Time{}, errors.Join(err, g.release(context.WithoutCancel(ctx)))
		}
		if !mine {
			continue // a newer generation exists: this number had been passed already
		}
		s.dropGenerations(ctx, gens, w)

		return g, sent, nil
	}
}

// nextGeneration returns the number of the generation to create when the lock may be
// taken now: there is none, or the newest is released or stale. Otherwise it waits one
// poll (LockTimeoutError after the timeout) and returns 0.
func (s *Store) nextGeneration(ctx context.Context, gens []generation, w *waiter) (uint64, error) {
	if len(gens) == 0 {
		return 1, nil
	}
	top := gens[len(gens)-1]
	st, found, err := s.state(ctx, top)
	switch {
	case err != nil:
		return 0, err
	case !found: // dropped meanwhile: a newer generation exists
	case st.released:
		return top.n + 1, nil
	case w.stale(st.age):
		w.takingOver(ctx, top.owner, st.age)

		return top.n + 1, nil
	}

	return 0, w.wait(ctx, top.owner)
}

// dropGenerations drops the generations older than the one just taken. A failure is
// left to the next run: an older generation holds nothing.
func (s *Store) dropGenerations(ctx context.Context, gens []generation, w *waiter) {
	for _, g := range gens {
		q := "DROP TABLE IF EXISTS " + sqlfile.QuoteName(g.name) + " SYNC"
		if _, err := s.db.ExecContext(s.ddlContext(ctx), q); err != nil {
			w.cfg.Logger.DebugContext(ctx, "an old generation of the lock was not dropped",
				"table", g.name, "error", err)
		}
	}
}

// generationLock is the generation n of the lock, created by owner.
type generationLock struct {
	s     *Store
	n     uint64
	name  string
	owner string
}

// create creates the generation; TABLE_ALREADY_EXISTS when another run was first.
func (g *generationLock) create(ctx context.Context) error {
	q := fmt.Sprintf(`CREATE TABLE %s
(
    at DateTime64(3) DEFAULT now64(3),
    released UInt8 DEFAULT 0
)
ENGINE = MergeTree
ORDER BY tuple()
COMMENT %s`, sqlfile.QuoteName(g.name), sqlfile.QuoteString(g.owner))
	_, err := g.s.db.ExecContext(g.s.ddlContext(ctx), q)
	if err != nil && !chsql.Is(err, chsql.TableAlreadyExists) {
		return fmt.Errorf("create lock table %s: %w", g.name, err)
	}

	return err
}

// write inserts a row of the generation: a heartbeat, or its release.
func (g *generationLock) write(ctx context.Context, released bool) error {
	r := 0
	if released {
		r = 1
	}
	q := "INSERT INTO " + sqlfile.QuoteName(g.name) + " (at, released) SETTINGS async_insert = 0 VALUES (now64(3), ?)"
	_, err := g.s.db.ExecContext(ctx, q, r)

	return err
}

// newest reports whether the generation is still the lock: the newest one, created by
// its owner, not released. by is the owner of the newest generation otherwise.
func (g *generationLock) newest(ctx context.Context) (bool, string, error) {
	gens, err := g.s.generations(ctx)
	if err != nil || len(gens) == 0 {
		return false, "", err
	}
	top := gens[len(gens)-1]
	if top.n != g.n || top.owner != g.owner {
		return false, top.owner, nil
	}
	st, found, err := g.s.state(ctx, top)

	return found && !st.released, "", err
}

// beat writes a heartbeat and reads the generations back.
func (g *generationLock) beat(ctx context.Context) (bool, string, error, error) {
	werr := g.write(ctx, false)
	mine, by, err := g.newest(ctx)

	return mine, by, werr, err
}

// release marks the generation released, when it is still the lock.
func (g *generationLock) release(ctx context.Context) error {
	mine, _, err := g.newest(ctx)
	if err != nil || !mine {
		return err
	}

	return g.write(ctx, true)
}
