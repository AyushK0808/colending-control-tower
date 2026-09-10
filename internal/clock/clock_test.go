package clock

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/config"
	"colending/internal/store"
)

// testPool opens a pool against the configured database, migrates it, and
// clears clock/audit state, skipping the test when no database is reachable
// — the unit suite must not require `docker compose up -d` to pass, but the
// integration behaviour of a database-backed clock cannot be tested any
// other way.
func testPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	env, err := config.Load()
	if err != nil {
		t.Skipf("config.Load: %v", err)
	}
	pool, err := store.Open(ctx, env.DatabaseURL)
	if err != nil {
		t.Skipf("no database reachable, skipping integration test: %v", err)
	}
	if _, err := store.Migrate(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE sim_clock, audit_log`); err != nil {
		pool.Close()
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

func TestClockSetAndNow(t *testing.T) {
	ctx, pool := testPool(t)
	db := New(pool)

	target := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	if _, err := db.Set(ctx, target, "tester", "initial set"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	got, err := db.Now(ctx)
	if err != nil {
		t.Fatalf("Now: %v", err)
	}
	if !got.Equal(target) {
		t.Fatalf("Now() = %v, want %v", got, target)
	}
}

func TestClockRefusesToMoveBackwards(t *testing.T) {
	ctx, pool := testPool(t)
	db := New(pool)

	first := time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
	if _, err := db.Set(ctx, first, "tester", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	earlier := first.Add(-time.Hour)
	if _, err := db.Set(ctx, earlier, "tester", "rewind attempt"); err == nil {
		t.Fatal("the clock accepted moving backwards")
	}

	// Rejection must not have moved the clock at all.
	got, err := db.Now(ctx)
	if err != nil {
		t.Fatalf("Now: %v", err)
	}
	if !got.Equal(first) {
		t.Fatalf("Now() = %v after a rejected rewind, want unchanged %v", got, first)
	}
}

func TestClockAdvance(t *testing.T) {
	ctx, pool := testPool(t)
	db := New(pool)

	start := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	if _, err := db.Set(ctx, start, "tester", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := db.Advance(ctx, 24*time.Hour, "tester", "advance one day")
	if err != nil {
		t.Fatalf("Advance: %v", err)
	}
	want := start.Add(24 * time.Hour)
	if !got.Equal(want) {
		t.Fatalf("Advance() = %v, want %v", got, want)
	}
}

func TestClockAdvanceRejectsNonPositive(t *testing.T) {
	ctx, pool := testPool(t)
	db := New(pool)

	if _, err := db.Set(ctx, time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC), "tester", "set"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := db.Advance(ctx, 0, "tester", "no-op"); err == nil {
		t.Fatal("Advance accepted a zero duration")
	}
	if _, err := db.Advance(ctx, -time.Hour, "tester", "backwards"); err == nil {
		t.Fatal("Advance accepted a negative duration")
	}
}

func TestClockNowBeforeInitReturnsHelpfulError(t *testing.T) {
	ctx, pool := testPool(t)
	db := New(pool)

	if _, err := db.Now(ctx); err == nil {
		t.Fatal("Now() on an uninitialised clock did not error")
	}
}
