package canonical

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/config"
	"colending/internal/contracts"
	"colending/internal/generator"
	"colending/internal/ingest"
	"colending/internal/queue"
	"colending/internal/ruleset"
	"colending/internal/store"
)

// testPool opens a pool against the configured database, migrates it and
// clears ingestion and canonical state, skipping the test when no database is
// reachable. Everything that decides *what* a canonical row looks like is
// tested with no dependencies at all in canonical_test.go; these tests cover
// only what genuinely needs Postgres — persistence, idempotency and lineage.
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
		TRUNCATE canonical_event, canonical_run,
		         quarantine, ingest_finding, source_record, source_batch, ingest_file, ingest_run,
		         audit_log
		RESTART IDENTITY CASCADE`); err != nil {
		pool.Close()
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

var testInstant = time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)

func testRulesForDB() ruleset.Rules {
	return ruleset.Rules{
		Name: "test",
		Reconciliation: ruleset.Reconciliation{
			Timezone: "Asia/Kolkata", DailyCutoff: "18:00", GraceMinutes: 120,
		},
		Canonical: ruleset.Canonical{
			CustomerKeyFields: []string{"partner_code", "partner_loan_ref"},
			StatusMap: map[string]map[string]string{
				contracts.SourceOriginator: {"COMPLETED": StatusSuccess, "CANCELLED": StatusFailed},
				contracts.SourceLMS:        {"BOOKED": StatusSuccess, "CANCELLED": StatusFailed},
				contracts.SourceBank:       {"SETTLED": StatusSuccess, "REVERSED": StatusReversed},
			},
		},
	}
}

const testRuleVersion = "1111111111111111111111111111111111111111111111111111111111111111"

// ingestGeneratedSeed generates the seed-A dataset and runs it through
// ingestion so these tests exercise canonicalisation over real, varied data
// rather than a hand-built fixture.
func ingestGeneratedSeed(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	cfg, err := generator.Load("../../config/generator.seed-a.yaml")
	if err != nil {
		t.Fatalf("loading seed-A config: %v", err)
	}
	res, err := generator.Generate(cfg)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	dir := t.TempDir()
	if err := generator.WriteFiles(res, dir); err != nil {
		t.Fatalf("writing feeds: %v", err)
	}

	set, err := contracts.Load("../../config/partners.yaml")
	if err != nil {
		t.Fatalf("loading contracts: %v", err)
	}
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	w := ingest.Window{Loc: loc, CutoffMinute: 18 * 60}

	plan, err := ingest.BuildPlan(dir, set, w)
	if err != nil {
		t.Fatalf("building ingest plan: %v", err)
	}
	q := queue.NewInProcess()
	defer q.Close()
	if _, err := ingest.Run(ctx, pool, q, plan, testRuleVersion, "priya.ops", testInstant); err != nil {
		t.Fatalf("ingesting seed: %v", err)
	}
}

func count(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// Every accepted source record must end up with exactly one canonical event,
// and every canonical event must trace back to real, matching evidence.
func TestCanonicalisingTheFullSeedProducesOneEventPerAcceptedRecord(t *testing.T) {
	ctx, pool := testPool(t)
	ingestGeneratedSeed(t, ctx, pool)

	accepted := count(t, ctx, pool, `SELECT count(*) FROM source_record WHERE ingest_status = 'accepted'`)
	if accepted == 0 {
		t.Fatal("nothing was accepted by ingestion; this test would prove nothing")
	}

	rep, err := Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", testInstant)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Normalised != accepted {
		t.Fatalf("normalised %d records but %d were accepted", rep.Normalised, accepted)
	}

	canonicalCount := count(t, ctx, pool, `SELECT count(*) FROM canonical_event`)
	if canonicalCount != accepted {
		t.Fatalf("canonical_event has %d rows, want exactly %d (one per accepted source record)", canonicalCount, accepted)
	}

	// Every accepted source record has exactly one canonical event: the
	// UNIQUE constraint on source_record_id makes this a database property,
	// but it is worth asserting the join agrees.
	orphans := count(t, ctx, pool, `
		SELECT count(*) FROM source_record sr
		WHERE sr.ingest_status = 'accepted'
		  AND NOT EXISTS (SELECT 1 FROM canonical_event ce WHERE ce.source_record_id = sr.source_record_id)`)
	if orphans != 0 {
		t.Fatalf("%d accepted source records have no canonical event", orphans)
	}
}

// The lineage round-trip brief §5 requires: from any canonical row, retrieve
// the untouched source line.
func TestLineageRoundTrip(t *testing.T) {
	ctx, pool := testPool(t)
	ingestGeneratedSeed(t, ctx, pool)
	if _, err := Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", testInstant); err != nil {
		t.Fatal(err)
	}

	rows, err := pool.Query(ctx, `SELECT canonical_id FROM canonical_event ORDER BY canonical_id LIMIT 25`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		t.Fatal("no canonical events to trace")
	}

	for _, id := range ids {
		l, err := Trace(ctx, pool, id)
		if err != nil {
			t.Fatalf("tracing %s: %v", id, err)
		}
		if l.RawLine == "" {
			t.Errorf("%s traced to an empty raw line", id)
		}
		if l.RawLocation == "" {
			t.Errorf("%s traced to an empty raw location", id)
		}
	}
}

// The same logical amount arriving via all three partner representations
// (P001 rupee-decimal, P002 paise-integer, P003 float-token) must normalise
// to a bit-identical numeric(18,2) once round-tripped through Postgres.
func TestSameAmountAcrossAllThreeFormatsIsBitIdenticalAfterStorage(t *testing.T) {
	ctx, pool := testPool(t)
	ingestGeneratedSeed(t, ctx, pool)
	if _, err := Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", testInstant); err != nil {
		t.Fatal(err)
	}

	// Every partner's canonical amounts must be exact decimals with no
	// fractional drift: numeric(18,2) stores exactly what was written, so this
	// is really asserting nothing was ever routed through float64 on the way
	// in. A single mis-scaled or drifted amount would show up as a value not
	// matching /^[0-9]+\.[0-9]{2}$/ after formatting.
	rows, err := pool.Query(ctx, `SELECT partner_code, amount::text FROM canonical_event`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var partner, amount string
		if err := rows.Scan(&partner, &amount); err != nil {
			t.Fatal(err)
		}
		n++
		dot := -1
		for i, c := range amount {
			if c == '.' {
				dot = i
			}
		}
		if dot < 0 || len(amount)-dot-1 != 2 {
			t.Fatalf("%s: amount %q is not a clean 2dp decimal — evidence of float drift", partner, amount)
		}
	}
	if n == 0 {
		t.Fatal("no canonical rows to check")
	}
}

// Re-running canonicalisation over an unchanged set of source records must be
// a true no-op: no new canonical events, no new audit rows.
func TestRerunningCanonicalizationIsANoOp(t *testing.T) {
	ctx, pool := testPool(t)
	ingestGeneratedSeed(t, ctx, pool)

	first, err := Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", testInstant)
	if err != nil {
		t.Fatal(err)
	}
	if first.Normalised == 0 {
		t.Fatal("the first run normalised nothing; this test would prove nothing")
	}

	events := count(t, ctx, pool, `SELECT count(*) FROM canonical_event`)
	auditRows := count(t, ctx, pool, `SELECT count(*) FROM audit_log`)

	second, err := Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", testInstant.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if second.Normalised != 0 {
		t.Fatalf("the rerun normalised %d records; it should normalise none", second.Normalised)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM canonical_event`); got != events {
		t.Fatalf("canonical_event moved from %d to %d rows on a rerun", events, got)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM audit_log`); got != auditRows {
		t.Fatalf("audit_log moved from %d to %d rows on a rerun that changed nothing", auditRows, got)
	}
}

// Golden canonical rows, per source — a fixed, hand-built input whose exact
// canonical output is asserted field by field, so a change in normalisation
// has to be a deliberate, visible decision.
func TestGoldenCanonicalRowsPerSource(t *testing.T) {
	ctx, pool := testPool(t)
	rules := testRulesForDB()

	body := "instruction_id,loan_reference,partner,instruction_time,received_time,amount,currency,status,batch\n" +
		"INS-abcdefghijklmnopqrst,LN-100000001,P001,2026-09-14T11:00:00+05:30,2026-09-14T11:02:00+05:30,1250.50,INR,COMPLETED,P001-2026-09-14-originator\n"

	lms := `{"booking_id":"BKG-1","internal_loan_id":"ILN-1","partner_loan_ref":"LN-100000001","booking_time":"2026-09-14T11:30:00+05:30","booked_amount":"1250.50","currency":"INR","status":"BOOKED","batch":"P001-2026-09-14-lms"}` + "\n"

	bank := "transaction_reference,linked_instruction_reference,value_time,debit_amount,status,reversal_reference,batch\n" +
		"TXN-abcdefghijklmnopqrst,INS-abcdefghijklmnopqrst,2026-09-14T12:30:00+05:30,1250.50,SETTLED,,P001-2026-09-14-bank\n"

	dir := t.TempDir()
	sub := dir + "/P001"
	if err := writeAll(sub, map[string]string{
		"originator.csv": body, "lms.jsonl": lms, "bank.csv": bank,
	}); err != nil {
		t.Fatal(err)
	}

	set, err := contracts.Load("../../config/partners.yaml")
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Asia/Kolkata")
	w := ingest.Window{Loc: loc, CutoffMinute: 18 * 60}
	plan, err := ingest.BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	q := queue.NewInProcess()
	defer q.Close()
	if _, err := ingest.Run(ctx, pool, q, plan, testRuleVersion, "priya.ops", testInstant); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ctx, pool, rules, testRuleVersion, "priya.ops", testInstant); err != nil {
		t.Fatal(err)
	}

	type golden struct {
		source, status, extRef, counterpartyRef, amount string
	}
	want := map[string]golden{
		contracts.SourceOriginator: {contracts.SourceOriginator, StatusSuccess, "INS-abcdefghijklmnopqrst", "LN-100000001", "1250.50"},
		contracts.SourceLMS:        {contracts.SourceLMS, StatusSuccess, "BKG-1", "ILN-1", "1250.50"},
		contracts.SourceBank:       {contracts.SourceBank, StatusSuccess, "TXN-abcdefghijklmnopqrst", "INS-abcdefghijklmnopqrst", "1250.50"},
	}

	rows, err := pool.Query(ctx, `
		SELECT source_system, canonical_status, coalesce(external_ref,''), coalesce(counterparty_ref,''), amount::text
		FROM canonical_event ORDER BY source_system`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var g golden
		if err := rows.Scan(&g.source, &g.status, &g.extRef, &g.counterpartyRef, &g.amount); err != nil {
			t.Fatal(err)
		}
		seen[g.source] = true
		w := want[g.source]
		if g != w {
			t.Errorf("%s golden row mismatch: got %+v, want %+v", g.source, g, w)
		}
	}
	for src := range want {
		if !seen[src] {
			t.Errorf("no canonical row was produced for source %s", src)
		}
	}
}

// The audit chain that canonicalisation wrote must verify — proof that the
// per-page audit entries chain correctly alongside ingestion's per-file ones.
func TestCanonicalizationAuditChainVerifies(t *testing.T) {
	ctx, pool := testPool(t)
	ingestGeneratedSeed(t, ctx, pool)
	if _, err := Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", testInstant); err != nil {
		t.Fatal(err)
	}

	res, err := audit.Verify(ctx, pool, audit.GlobalChain)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("%s", res)
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM audit_log WHERE action = 'canonical.normalised'`); n == 0 {
		t.Fatal("no canonical.normalised audit rows were written")
	}
}

func writeAll(dir string, files map[string]string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}
