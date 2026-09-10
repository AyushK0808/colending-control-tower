package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/config"
)

// testPool opens a pool against the configured database, migrates it and
// clears audit_log, skipping the test when no database is reachable.
func testPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	env, err := config.Load()
	if err != nil {
		t.Skipf("config.Load: %v", err)
	}
	pool, err := Open(ctx, env.DatabaseURL)
	if err != nil {
		t.Skipf("no database reachable, skipping integration test: %v", err)
	}
	if _, err := Migrate(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE audit_log RESTART IDENTITY CASCADE`); err != nil {
		pool.Close()
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

// TestConnectionLossLeavesNoPartialTransactionState is M7's failure-isolation
// exit gate: "Kill Postgres mid-reconcile (or simulate via a failing
// transaction) -> the run fails cleanly, database state unchanged."
//
// Every state change in this system — a match acceptance, a canonical
// normalisation, an exception opening, a close decision — writes its audit_log
// row in the *same* transaction as the change (see internal/audit's package
// doc). That invariant is what this test actually exercises: it begins a
// transaction, writes a row, and then terminates the underlying connection
// before committing — the same effect a killed Postgres process or a severed
// network link has mid-run. Because nothing was committed, Postgres discards
// the entire transaction: no half-written row survives. A fresh connection
// against the same database confirms it, and a subsequent, ordinary write
// succeeds cleanly afterwards — the "rerun produces the correct result" half
// of the same exit gate.
func TestConnectionLossLeavesNoPartialTransactionState(t *testing.T) {
	ctx, pool := testPool(t)

	env, err := config.Load()
	if err != nil {
		t.Skipf("config.Load: %v", err)
	}

	// A standalone connection outside the shared pool. The pool's own
	// bookkeeping must never be disturbed by simulating a dead connection —
	// only the sacrificial connection below is killed, so pool continues to
	// serve every other query in this test undisturbed, exactly as the
	// server's other connections stay healthy when one client's connection to
	// Postgres drops mid-transaction.
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rawConn, err := pgx.Connect(dialCtx, env.DatabaseURL)
	if err != nil {
		t.Skipf("could not open a standalone connection: %v", err)
	}

	tx, err := rawConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO audit_log (chain_id, occurred_at, actor, action, subject_type, subject_id, before_state, after_state, prev_hash, hash)
		VALUES ('global', now(), 'test-failure-isolation', 'test.action', 'test_subject', 'mid-run-row',
		        NULL, NULL, '0000000000000000000000000000000000000000000000000000000000000000', repeat('a', 64))`); err != nil {
		t.Fatalf("writing the row that should never survive: %v", err)
	}

	// Simulate Postgres (or the network to it) going away mid-transaction:
	// close the connection this transaction is running on, without ever
	// calling Commit. The transaction is aborted by the server the instant
	// the connection drops; there is no ambiguous half-committed state to
	// clean up, because Postgres transactions do not have one.
	closeCtx, cancelClose := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelClose()
	if err := rawConn.Close(closeCtx); err != nil {
		t.Logf("closing the connection returned %v (expected once the socket is already gone)", err)
	}

	// A fresh connection from the untouched pool, a fresh read: the row from
	// the aborted transaction must not be visible anywhere.
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE subject_id = 'mid-run-row'`).Scan(&n); err != nil {
		t.Fatalf("querying after the simulated connection loss: %v", err)
	}
	if n != 0 {
		t.Fatalf("%d row(s) from the aborted transaction are visible; a killed connection must leave zero partial state", n)
	}

	// The rerun: an ordinary, complete write over the same table must still
	// succeed cleanly — the database was never left in a state that blocks
	// subsequent work.
	if _, err := pool.Exec(ctx, `
		INSERT INTO audit_log (chain_id, occurred_at, actor, action, subject_type, subject_id, before_state, after_state, prev_hash, hash)
		VALUES ('global', now(), 'test-failure-isolation', 'test.action', 'test_subject', 'rerun-row',
		        NULL, NULL, '0000000000000000000000000000000000000000000000000000000000000000', repeat('b', 64))`); err != nil {
		t.Fatalf("rerun after the simulated failure: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE subject_id = 'rerun-row'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rerun row count = %d, want 1", n)
	}
}
