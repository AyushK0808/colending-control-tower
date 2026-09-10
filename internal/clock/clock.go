// Package clock owns the simulated clock that every financial transition
// reads "now" through.
//
// A shared, database-backed clock — rather than the wall clock — is what
// makes "change a timing window or close threshold through config, rerun,
// explain the result" (brief §11) answerable on demand instead of by waiting
// for real time to pass. Any package that reads time.Now() directly for a
// financial decision has broken determinism; internal/clock is the only
// sanctioned door.
package clock

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
)

// clockLockID guards read-modify-write of the single clock row so two
// concurrent `ctl clock advance` invocations cannot race.
const clockLockID int64 = 8_314_770_002

// Clock reads and advances the simulated clock. It is the sole interface any
// package should depend on to learn the current business time.
type Clock interface {
	Now(ctx context.Context) (time.Time, error)
}

// DB is a Postgres-backed Clock. It also exposes Set and Advance, which
// `ctl clock` uses; ordinary readers only ever need Now.
type DB struct {
	pool *pgxpool.Pool
}

// New returns a Postgres-backed clock over pool.
func New(pool *pgxpool.Pool) *DB { return &DB{pool: pool} }

// Now returns the current simulated time. The clock must have been
// initialised with Set first — there is no implicit fallback to the wall
// clock, because a silent fallback is exactly the kind of thing that makes a
// "same seed, same result" claim false on a machine where nobody ran `ctl
// clock set`.
func (d *DB) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := d.pool.QueryRow(ctx, `SELECT now FROM sim_clock WHERE id`).Scan(&now)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("clock: not initialised — run `ctl clock set --to <rfc3339>` first")
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("clock: reading: %w", err)
	}
	return now.UTC(), nil
}

// Set moves the clock to an absolute time, audited under the given actor.
// It refuses to move the clock backwards: a financial system that can be
// rewound to before decisions it already made is not one whose reruns can be
// trusted.
func (d *DB) Set(ctx context.Context, to time.Time, actor, reason string) (time.Time, error) {
	return d.write(ctx, to, actor, reason, "clock.set")
}

// Advance moves the clock forward by a duration, audited under the given
// actor.
func (d *DB) Advance(ctx context.Context, by time.Duration, actor, reason string) (time.Time, error) {
	if by <= 0 {
		return time.Time{}, fmt.Errorf("clock: advance duration must be positive, got %s", by)
	}
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("clock: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, clockLockID); err != nil {
		return time.Time{}, fmt.Errorf("clock: locking: %w", err)
	}

	var current time.Time
	err = tx.QueryRow(ctx, `SELECT now FROM sim_clock WHERE id FOR UPDATE`).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("clock: not initialised — run `ctl clock set --to <rfc3339>` first")
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("clock: reading current value: %w", err)
	}

	next := current.Add(by)
	if err := d.writeLocked(ctx, tx, current, next, actor, "clock.advance", by.String()); err != nil {
		return time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, fmt.Errorf("clock: commit: %w", err)
	}
	return next.UTC(), nil
}

func (d *DB) write(ctx context.Context, to time.Time, actor, reason, action string) (time.Time, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("clock: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, clockLockID); err != nil {
		return time.Time{}, fmt.Errorf("clock: locking: %w", err)
	}

	var current time.Time
	err = tx.QueryRow(ctx, `SELECT now FROM sim_clock WHERE id FOR UPDATE`).Scan(&current)
	hasCurrent := true
	if errors.Is(err, pgx.ErrNoRows) {
		hasCurrent = false
	} else if err != nil {
		return time.Time{}, fmt.Errorf("clock: reading current value: %w", err)
	}

	if hasCurrent && to.Before(current) {
		return time.Time{}, fmt.Errorf("clock: refusing to move backwards from %s to %s",
			current.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339))
	}

	if err := d.writeLocked(ctx, tx, current, to, actor, action, reason); err != nil {
		return time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, fmt.Errorf("clock: commit: %w", err)
	}
	return to.UTC(), nil
}

// writeLocked performs the upsert and audit append. Caller must already hold
// the advisory lock and be inside tx.
func (d *DB) writeLocked(ctx context.Context, tx pgx.Tx, before, after time.Time, actor, action, reason string) error {
	now := after.UTC()
	if _, err := tx.Exec(ctx, `
		INSERT INTO sim_clock (id, now, updated_at, updated_by)
		VALUES (true, $1, $1, $2)
		ON CONFLICT (id) DO UPDATE SET now = EXCLUDED.now, updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
		now, actor,
	); err != nil {
		return fmt.Errorf("clock: writing: %w", err)
	}

	var beforeState any
	if !before.IsZero() {
		beforeState = map[string]any{"now": before.UTC().Format(time.RFC3339Nano)}
	}

	// Audit events about the clock itself are timestamped by the wall clock,
	// not the simulated one — the simulated clock is the subject of the entry,
	// not an appropriate timestamp for it.
	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt:  time.Now().UTC(),
		Actor:       actor,
		Action:      action,
		SubjectType: "sim_clock",
		SubjectID:   "global",
		Before:      beforeState,
		After:       map[string]any{"now": now.Format(time.RFC3339Nano)},
		Reason:      reason,
	}); err != nil {
		return err
	}
	return nil
}
