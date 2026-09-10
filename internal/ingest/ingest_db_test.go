package ingest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/config"
	"colending/internal/queue"
	"colending/internal/store"
)

// testPool opens a pool against the configured database, migrates it and
// clears ingestion state, skipping the test when no database is reachable.
// The deterministic core of this package is tested with no dependencies at
// all; these tests cover only what genuinely needs Postgres.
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
	if _, err := pool.Exec(ctx, `
		TRUNCATE quarantine, ingest_finding, source_record, source_batch, ingest_file, ingest_run, audit_log
		RESTART IDENTITY CASCADE`); err != nil {
		pool.Close()
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

const testRuleVersion = "0000000000000000000000000000000000000000000000000000000000000000"

var testInstant = time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)

func ingestOnce(t *testing.T, ctx context.Context, pool *pgxpool.Pool, dir string, at time.Time) Report {
	t.Helper()
	plan, err := BuildPlan(dir, testContracts(t), testWindow(t))
	if err != nil {
		t.Fatal(err)
	}
	q := queue.NewInProcess()
	defer q.Close()

	rep, err := Run(ctx, pool, q, plan, testRuleVersion, "priya.ops", at)
	if err != nil {
		t.Fatalf("ingest run: %v", err)
	}
	return rep
}

func count(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// The first half of §8 idempotency. A file delivered twice is a retry:
// zero new source records, an audit row saying so, and NOT an exception.
func TestDuplicateFileProducesNoNewRecordsAndIsNotAnException(t *testing.T) {
	ctx, pool := testPool(t)

	body := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
	)
	dir := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": body}})

	first := ingestOnce(t, ctx, pool, dir, testInstant)
	if first.RowsAccepted != 2 || first.FilesSkipped != 0 {
		t.Fatalf("first run: %d accepted, %d skipped; want 2/0", first.RowsAccepted, first.FilesSkipped)
	}
	before := count(t, ctx, pool, `SELECT count(*) FROM source_record`)

	second := ingestOnce(t, ctx, pool, dir, testInstant.Add(time.Hour))
	if second.FilesSkipped != 1 {
		t.Fatalf("the same bytes were ingested again instead of being skipped: %+v", second)
	}
	if second.RowsAccepted != 0 {
		t.Fatalf("a redelivered file produced %d new records; it must produce none", second.RowsAccepted)
	}
	if after := count(t, ctx, pool, `SELECT count(*) FROM source_record`); after != before {
		t.Fatalf("source_record grew from %d to %d on a redelivery", before, after)
	}

	if n := count(t, ctx, pool,
		`SELECT count(*) FROM audit_log WHERE action = 'ingest.duplicate_file'`); n != 1 {
		t.Errorf("%d audit rows for the duplicate delivery, want exactly 1", n)
	}
	// The other half of idempotency must not have fired: a redelivered file
	// is not a duplicate business event.
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM ingest_finding WHERE code = $1`, FindingDuplicateBusinessEvent); n != 0 {
		t.Errorf("a redelivered file raised %d duplicate-business-event findings; it must raise none", n)
	}
}

// The second half of §8 idempotency, and it must behave differently: the
// same business event submitted twice is recorded for a human, never
// deduplicated.
func TestDuplicateBusinessEventIsRecordedAndBothRecordsAreStored(t *testing.T) {
	ctx, pool := testPool(t)

	first := p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount)
	second := strings.Replace(first, "INS-", "INS-DUP", 1)
	dir := writeTree(t, map[string]map[string]string{
		"P001": {"originator.csv": p001Originator(first, second)},
	})

	rep := ingestOnce(t, ctx, pool, dir, testInstant)
	if rep.RowsAccepted != 2 {
		t.Fatalf("%d records accepted, want both", rep.RowsAccepted)
	}
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM ingest_finding WHERE code = $1`, FindingDuplicateBusinessEvent); n != 1 {
		t.Fatalf("%d duplicate-business-event findings, want 1", n)
	}
	// And it is not quarantine: both records are usable.
	if n := count(t, ctx, pool, `SELECT count(*) FROM quarantine`); n != 0 {
		t.Errorf("a duplicate business event produced %d quarantine rows; it is a finding, not a rejection", n)
	}
}

// Immutability is a database property, not a code convention.
func TestSourceRecordCannotBeUpdatedOrDeleted(t *testing.T) {
	ctx, pool := testPool(t)

	dir := writeTree(t, map[string]map[string]string{
		"P001": {"originator.csv": p001Originator(p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount))},
	})
	ingestOnce(t, ctx, pool, dir, testInstant)

	if _, err := pool.Exec(ctx, `UPDATE source_record SET amount = 1`); err == nil {
		t.Fatal("source_record accepted an UPDATE; it must be append-only")
	} else if !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("UPDATE failed for the wrong reason: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM source_record`); err == nil {
		t.Fatal("source_record accepted a DELETE; it must be append-only")
	}
}

// A malformed row lands as evidence with a reason, and the good rows in the
// same batch still reach the database.
func TestMalformedRowIsStoredWithItsReasonAndTheBatchStillSeals(t *testing.T) {
	ctx, pool := testPool(t)

	body := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		"broken,row",
		p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
	)
	dir := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": body}})
	rep := ingestOnce(t, ctx, pool, dir, testInstant)

	if rep.RowsAccepted != 2 || rep.RowsQuarantined != 1 {
		t.Fatalf("%d accepted, %d quarantined; want 2/1", rep.RowsAccepted, rep.RowsQuarantined)
	}
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM quarantine WHERE reason_code = $1`, ReasonMalformedRow); n != 1 {
		t.Errorf("%d MALFORMED_ROW quarantine rows, want 1", n)
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM source_batch WHERE sealed`); n != 1 {
		t.Errorf("%d sealed batches, want 1 — a bad row must not stop its batch sealing", n)
	}

	// The evidence survives verbatim.
	var raw string
	if err := pool.QueryRow(ctx,
		`SELECT raw_line FROM quarantine WHERE reason_code = $1`, ReasonMalformedRow).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "broken,row" {
		t.Errorf("the offending line was stored as %q", raw)
	}
}

// A truncated file leaves the database exactly as it found it, apart from
// the evidence that it arrived broken.
func TestTruncatedFileLeavesPriorResultsIntact(t *testing.T) {
	ctx, pool := testPool(t)

	good := writeTree(t, map[string]map[string]string{
		"P001": {"originator.csv": p001Originator(
			p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
			p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
		)},
	})
	ingestOnce(t, ctx, pool, good, testInstant)
	before := count(t, ctx, pool, `SELECT count(*) FROM source_record`)

	truncatedBody := p001Originator(p001Row("LN-100000003", "2026-09-14T11:07:00", p001Amount))
	truncatedBody = truncatedBody[:len(truncatedBody)-9]
	bad := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": truncatedBody}})

	rep := ingestOnce(t, ctx, pool, bad, testInstant.Add(time.Hour))
	if rep.FilesFailed != 1 {
		t.Fatalf("the truncated file was not rejected: %+v", rep)
	}
	if after := count(t, ctx, pool, `SELECT count(*) FROM source_record`); after != before {
		t.Fatalf("source_record moved from %d to %d; prior results must be intact", before, after)
	}
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM quarantine WHERE reason_code = $1`, ReasonTruncatedFile); n != 1 {
		t.Errorf("%d TRUNCATED_FILE quarantine rows, want 1", n)
	}
	// Its bytes are not claimed as ingested: a corrected redelivery must work.
	if n := count(t, ctx, pool, `SELECT count(*) FROM ingest_file`); n != 1 {
		t.Errorf("%d files recorded as ingested; the truncated one must not be among them", n)
	}
}

// The whole generated dataset lands, and every state change it made is in
// the audit chain.
func TestFullSeedIngestsAndTheChainVerifies(t *testing.T) {
	ctx, pool := testPool(t)

	dir, _ := generated(t)
	rep := ingestOnce(t, ctx, pool, dir, testInstant)

	if rep.RowsAccepted+rep.RowsQuarantined < 5000 {
		t.Fatalf("only %d records landed; the seed-A dataset exceeds 5,000",
			rep.RowsAccepted+rep.RowsQuarantined)
	}
	if rep.BatchesSealed == 0 {
		t.Fatal("no batches were sealed")
	}
	// Nine files, nine ingest audit rows, plus the findings summary.
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM audit_log WHERE action = 'ingest.file_ingested'`); n != rep.FilesSeen {
		t.Errorf("%d file-ingested audit rows for %d files", n, rep.FilesSeen)
	}
	// P003 declares nothing, so its batches must be recorded as unassertable
	// rather than balanced.
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM source_batch WHERE partner_code = 'P003' AND control_total_assertable`); n != 0 {
		t.Errorf("%d P003 batches claim an assertable control total", n)
	}
	if n := count(t, ctx, pool,
		`SELECT count(*) FROM source_batch WHERE partner_code = 'P003' AND control_total_ok IS NOT NULL`); n != 0 {
		t.Errorf("%d P003 batches carry a control-total verdict they cannot have earned", n)
	}
}

// Idempotent reruns, end to end. Re-ingesting an unchanged directory must
// leave the database exactly as it was: no new records, no new findings, and
// no new audit rows — because nothing changed, and an audit entry records a
// change.
func TestRerunningAnUnchangedDirectoryChangesNothing(t *testing.T) {
	ctx, pool := testPool(t)

	dir, _ := generated(t)
	first := ingestOnce(t, ctx, pool, dir, testInstant)
	if first.FindingsRecorded == 0 {
		t.Fatal("the first run recorded no findings; this test would then prove nothing")
	}

	records := count(t, ctx, pool, `SELECT count(*) FROM source_record`)
	findings := count(t, ctx, pool, `SELECT count(*) FROM ingest_finding`)
	batches := count(t, ctx, pool, `SELECT count(*) FROM source_batch`)
	auditRows := count(t, ctx, pool, `SELECT count(*) FROM audit_log`)

	second := ingestOnce(t, ctx, pool, dir, testInstant.Add(24*time.Hour))
	if second.FilesSkipped != second.FilesSeen {
		t.Fatalf("%d of %d files were re-ingested; all of them should have been skipped",
			second.FilesSeen-second.FilesSkipped, second.FilesSeen)
	}
	if second.FindingsRecorded != 0 {
		t.Errorf("the rerun recorded %d findings; re-observing is not a new finding", second.FindingsRecorded)
	}
	if second.FindingsObserved != first.FindingsObserved {
		t.Errorf("the rerun observed %d findings, the first run %d — the plan is not deterministic",
			second.FindingsObserved, first.FindingsObserved)
	}

	for _, c := range []struct {
		what string
		sql  string
		want int
	}{
		{"source_record", `SELECT count(*) FROM source_record`, records},
		{"ingest_finding", `SELECT count(*) FROM ingest_finding`, findings},
		{"source_batch", `SELECT count(*) FROM source_batch`, batches},
	} {
		if got := count(t, ctx, pool, c.sql); got != c.want {
			t.Errorf("%s moved from %d to %d on a rerun", c.what, c.want, got)
		}
	}
	// The rerun writes one duplicate-file audit row per skipped file and
	// nothing else: the retries are recorded, the state is not touched.
	wantAudit := auditRows + second.FilesSkipped
	if got := count(t, ctx, pool, `SELECT count(*) FROM audit_log`); got != wantAudit {
		t.Errorf("audit_log moved from %d to %d, want %d — one row per skipped delivery and no more",
			auditRows, got, wantAudit)
	}
}

// The chain that ingestion wrote must verify. This is the guard that caught
// audit_log.run_id being char(64), where blank padding altered the value that
// had been hashed.
func TestIngestionAuditChainVerifies(t *testing.T) {
	ctx, pool := testPool(t)

	dir, _ := generated(t)
	ingestOnce(t, ctx, pool, dir, testInstant)

	res, err := audit.Verify(ctx, pool, audit.GlobalChain)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("%s", res)
	}
	if res.Rows == 0 {
		t.Fatal("the chain is empty; ingestion wrote no audit rows at all")
	}
}
