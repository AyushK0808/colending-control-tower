package ruleset

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/config"
	"colending/internal/store"
)

// testPool opens a pool against the configured database, migrates it, and
// clears ruleset/audit state, skipping the test when no database is
// reachable.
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
	if _, err := pool.Exec(ctx, `TRUNCATE ruleset, audit_log`); err != nil {
		pool.Close()
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

func TestActivateThenReactivateSameFileIsNoOp(t *testing.T) {
	ctx, pool := testPool(t)
	now := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)

	spec, err := LoadFile("../../config/ruleset.baseline.yaml")
	if err != nil {
		t.Fatal(err)
	}

	first, err := Activate(ctx, pool, spec, "tester", now)
	if err != nil {
		t.Fatalf("first activate: %v", err)
	}
	if first.NoOp {
		t.Fatal("the first activation reported itself a no-op")
	}

	var rowCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ruleset`).Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if rowCount != 1 {
		t.Fatalf("ruleset table has %d rows after one activation, want 1", rowCount)
	}

	second, err := Activate(ctx, pool, spec, "tester", now)
	if err != nil {
		t.Fatalf("second activate: %v", err)
	}
	if !second.NoOp {
		t.Fatal("re-activating an unchanged file was not reported as a no-op")
	}
	if second.ConfigHash != first.ConfigHash {
		t.Fatalf("hash changed on reactivation: %s vs %s", first.ConfigHash, second.ConfigHash)
	}

	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ruleset`).Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if rowCount != 1 {
		t.Fatalf("ruleset table has %d rows after a no-op reactivation, want 1", rowCount)
	}

	hash, name, ok, err := Active(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || hash != spec.ConfigHash || name != spec.Name {
		t.Fatalf("Active() = %s/%s/%v, want %s/%s/true", hash, name, ok, spec.ConfigHash, spec.Name)
	}
}

func TestActivateSwitchingRulesetsDeactivatesThePrevious(t *testing.T) {
	ctx, pool := testPool(t)
	now := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)

	a := writeFile(t, "name: ruleset-a\ngrace_minutes: 60\n")
	b := writeFile(t, "name: ruleset-b\ngrace_minutes: 90\n")

	specA, err := LoadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	specB, err := LoadFile(b)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Activate(ctx, pool, specA, "tester", now); err != nil {
		t.Fatalf("activate A: %v", err)
	}
	if _, err := Activate(ctx, pool, specB, "tester", now.Add(time.Minute)); err != nil {
		t.Fatalf("activate B: %v", err)
	}

	hash, name, ok, err := Active(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || hash != specB.ConfigHash || name != specB.Name {
		t.Fatalf("Active() = %s/%s/%v, want ruleset B active", hash, name, ok)
	}

	var activeCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ruleset WHERE active`).Scan(&activeCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 1 {
		t.Fatalf("%d rulesets are active, want exactly 1", activeCount)
	}

	// Reactivating A must be possible and must again leave exactly one active row.
	if _, err := Activate(ctx, pool, specA, "tester", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("reactivate A: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ruleset WHERE active`).Scan(&activeCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 1 {
		t.Fatalf("%d rulesets are active after switching back, want exactly 1", activeCount)
	}
}

func TestActivateRequiresActor(t *testing.T) {
	ctx, pool := testPool(t)
	spec, err := LoadFile("../../config/ruleset.baseline.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Activate(ctx, pool, spec, "", time.Now()); err == nil {
		t.Fatal("Activate accepted an empty actor")
	}
}
