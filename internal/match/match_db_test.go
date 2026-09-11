package match

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/canonical"
	"colending/internal/config"
	"colending/internal/contracts"
	"colending/internal/generator"
	"colending/internal/ingest"
	"colending/internal/queue"
	"colending/internal/ruleset"
	"colending/internal/store"
)

// testPool opens a pool against the configured database, migrates it and
// clears every table this package touches, skipping the test when no
// database is reachable. The deterministic core — every matching decision —
// is tested with no dependencies at all in match_test.go; these tests cover
// only what genuinely needs Postgres: persistence, idempotency, the
// structural constraint, and the ledger-fold comparison.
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
		TRUNCATE match_proposal, control_total_snapshot, match_trace, match_member, match_group, recon_run,
		         canonical_event, canonical_run,
		         quarantine, ingest_finding, source_record, source_batch, ingest_file, ingest_run,
		         audit_log
		RESTART IDENTITY CASCADE`); err != nil {
		pool.Close()
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

const testRuleVersion = "2222222222222222222222222222222222222222222222222222222222222222"

func testRulesForDB() ruleset.Rules {
	return ruleset.Rules{
		Name: "test",
		Reconciliation: ruleset.Reconciliation{
			Timezone: "Asia/Kolkata", DailyCutoff: "18:00", GraceMinutes: 120,
		},
		Canonical: ruleset.Canonical{
			CustomerKeyFields: []string{"partner_code", "partner_loan_ref"},
			StatusMap: map[string]map[string]string{
				contracts.SourceOriginator: {
					"COMPLETED": "SUCCESS", "CANCELLED": "FAILED",
				},
				contracts.SourceLMS: {
					"BOOKED": "SUCCESS", "CANCELLED": "FAILED",
				},
				contracts.SourceBank: {
					"SETTLED": "SUCCESS", "REVERSED": "REVERSED",
				},
			},
		},
		Matching: ruleset.Matching{
			WindowDays: 0, MaxFanOut: 6, UnreferencedCorroborationMaxFanOut: 6,
		},
	}
}

// ingestAndCanonicalizeSeed runs the full pipeline up to (but not including)
// reconciliation, over the committed seed-A generator config, so these tests
// exercise matching over real, varied, adversarial data rather than a
// hand-built fixture.
func ingestAndCanonicalizeSeed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, at time.Time) {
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
	if _, err := ingest.Run(ctx, pool, q, plan, testRuleVersion, "priya.ops", at); err != nil {
		t.Fatalf("ingesting seed: %v", err)
	}

	if _, err := canonical.Run(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", at); err != nil {
		t.Fatalf("canonicalising seed: %v", err)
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

// --- The gate's headline properties ----------------------------------------

// The decoy sum-match must never be matched, on real generated data: its
// value equals the sum of instructions that are already, correctly, matched
// elsewhere, so no candidate combination is ever available to it.
func TestDecoySumMatchesAreNeverMatchedOnRealData(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10) // past every grace window
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	decoys := count(t, ctx, pool, `
		SELECT count(*) FROM source_record WHERE raw_line LIKE 'TXN-DEC-%'`)
	if decoys == 0 {
		t.Fatal("no decoy records were found in the generated seed; this test would prove nothing")
	}
	matchedDecoys := count(t, ctx, pool, `
		SELECT count(*) FROM canonical_event ce
		JOIN source_record sr ON sr.source_record_id = ce.source_record_id
		WHERE sr.raw_line LIKE 'TXN-DEC-%' AND ce.recon_state = 'matched'`)
	if matchedDecoys != 0 {
		t.Fatalf("%d of %d decoy sum-matches were matched; the exit gate requires none", matchedDecoys, decoys)
	}
}

// Property test: no canonical event belongs to two accepted match groups.
// Structurally guaranteed by match_member's UNIQUE(canonical_id), but this
// confirms the application never even attempts it under real data.
func TestNoCanonicalEventInTwoAcceptedGroups(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, at); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	n := count(t, ctx, pool, `
		SELECT count(*) FROM (
			SELECT canonical_id FROM match_member GROUP BY canonical_id HAVING count(*) > 1
		) d`)
	if n != 0 {
		t.Fatalf("%d canonical events belong to more than one match group", n)
	}
	if groups := count(t, ctx, pool, `SELECT count(*) FROM match_group`); groups == 0 {
		t.Fatal("no groups were formed at all; this test would prove nothing")
	}
}

// The database constraint itself: a direct attempt to insert a second
// membership row for an already-claimed canonical_id must be refused.
func TestOneAcceptedMatchPerEventIsADatabaseConstraint(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, at); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	var canonicalID, existingGroup string
	err := pool.QueryRow(ctx, `SELECT canonical_id, match_group_id FROM match_member LIMIT 1`).Scan(&canonicalID, &existingGroup)
	if err != nil {
		t.Fatalf("no match_member rows to test against: %v", err)
	}

	// Fabricate a second group and attempt to claim the same canonical_id.
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_group (match_group_id, level, evidence, rule_version, accepted_at, match_run_id)
		VALUES ('zzzzzzzzzzzzzzzzzzzz', 'L1_EXACT', '{}'::jsonb, $1, now(), 'test-run')`, testRuleVersion); err != nil {
		t.Fatalf("setting up the fabricated group: %v", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO match_member (match_group_id, canonical_id, role) VALUES ('zzzzzzzzzzzzzzzzzzzz', $1, 'bank_leg')`,
		canonicalID)
	if err == nil {
		t.Fatal("a second membership for an already-matched canonical_id was accepted; the database must refuse it")
	}
}

// Composite match counts recovered from real generated data must match the
// generator's own configured composite counts exactly — the strongest
// possible confirmation that the matcher is finding the real shapes, not an
// approximation of them.
func TestCompositeMatchCountsRecoverGroundTruthCounts(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, at); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	// From config/generator.seed-a.yaml: referenced_split_count: 25,
	// unreferenced_split_count: 20, net_settlement_count: 15.
	referenced := count(t, ctx, pool, `SELECT count(*) FROM match_group WHERE level = 'L2_COMPOSITE_REFERENCED'`)
	unreferenced := count(t, ctx, pool, `SELECT count(*) FROM match_group WHERE level = 'L2_COMPOSITE_UNREFERENCED'`)

	if referenced != 25 {
		t.Errorf("referenced composite matches = %d, want 25 (config/generator.seed-a.yaml referenced_split_count)", referenced)
	}
	if unreferenced != 35 {
		t.Errorf("unreferenced composite matches = %d, want 35 (unreferenced_split_count 20 + net_settlement_count 15)", unreferenced)
	}
}

// The control equation must balance in count and INR, per batch, with
// unaccounted == 0 exactly.
func TestControlEquationBalancesExactly(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10)
	rep, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(rep.Assertion.Batches) == 0 {
		t.Fatal("no batches were asserted; this test would prove nothing")
	}
	for _, b := range rep.Assertion.Batches {
		if b.UnaccountedCount != 0 {
			t.Errorf("batch %s: unaccounted count = %d, want 0", b.BatchKey, b.UnaccountedCount)
		}
		if !b.UnaccountedINR.IsZero() {
			t.Errorf("batch %s: unaccounted INR = %s, want 0.00", b.BatchKey, b.UnaccountedINR)
		}
	}
	if !rep.Assertion.OK() {
		t.Fatalf("assertion reports not OK: %s", rep.Assertion.FirstFailure())
	}
}

// Timing item is pending before expiry, unresolved after clock advance, and
// the transition is in the chain.
func TestTimingItemTransitionsPendingToUnresolvedAcrossClockAdvance(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC) // well before any cut-off+grace for this seed
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, at); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	pendingBefore := count(t, ctx, pool, `SELECT count(*) FROM canonical_event WHERE recon_state = 'pending'`)
	if pendingBefore == 0 {
		t.Fatal("nothing is pending after the first run; this test would prove nothing")
	}

	var oneID string
	if err := pool.QueryRow(ctx, `SELECT canonical_id FROM canonical_event WHERE recon_state = 'pending' LIMIT 1`).Scan(&oneID); err != nil {
		t.Fatal(err)
	}

	far := at.AddDate(0, 0, 10)
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile after advancing: %v", err)
	}

	var state string
	if err := pool.QueryRow(ctx, `SELECT recon_state FROM canonical_event WHERE canonical_id = $1`, oneID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "unresolved" && state != "matched" {
		t.Fatalf("previously-pending event %s is now %q, want unresolved (or matched, if its counterpart arrived)", oneID, state)
	}
	if count(t, ctx, pool, `SELECT count(*) FROM canonical_event WHERE recon_state = 'pending'`) != 0 {
		t.Fatal("items are still pending after advancing well past every grace window")
	}

	if n := count(t, ctx, pool, `
		SELECT count(*) FROM audit_log WHERE action IN ('match.pending','match.unresolved') AND subject_id = $1`, oneID); n < 2 {
		t.Fatalf("expected at least 2 audit rows (pending then unresolved) for %s, got %d", oneID, n)
	}
}

// Rerun of a sealed batch → identical state hash, zero new business effect.
func TestRerunOfReconciliationIsANoOp(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10)
	first, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far)
	if err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	if len(first.GroupsFormed) == 0 {
		t.Fatal("the first run formed no groups; this test would prove nothing")
	}

	groups := count(t, ctx, pool, `SELECT count(*) FROM match_group`)
	members := count(t, ctx, pool, `SELECT count(*) FROM match_member`)
	auditRows := count(t, ctx, pool, `SELECT count(*) FROM audit_log`)

	second, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far.Add(time.Hour))
	if err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if len(second.GroupsFormed) != 0 {
		t.Fatalf("the rerun formed new groups: %+v", second.GroupsFormed)
	}
	if second.NewlyPending != 0 || second.NewlyUnresolved != 0 {
		t.Fatalf("the rerun caused new transitions: pending=%d unresolved=%d", second.NewlyPending, second.NewlyUnresolved)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM match_group`); got != groups {
		t.Errorf("match_group moved from %d to %d rows on a rerun", groups, got)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM match_member`); got != members {
		t.Errorf("match_member moved from %d to %d rows on a rerun", members, got)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM audit_log`); got != auditRows {
		t.Errorf("audit_log moved from %d to %d rows on a rerun that changed nothing", auditRows, got)
	}
}

// `verify full` == incremental: the state a normal reconcile run produces
// must equal a fresh, from-source recompute.
func TestVerifyFullAgreesWithIncrementalReconcile(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10)
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	res, err := VerifyFull(ctx, pool, rules, testRuleVersion, "priya.ops", far)
	if err != nil {
		t.Fatalf("verify full: %v", err)
	}
	if !res.OK {
		t.Fatalf("verify full diverged: %s", res)
	}
	if res.RowsCompared == 0 {
		t.Fatal("verify full compared zero rows; this test would prove nothing")
	}
}

// `verify full` must catch a real divergence, not merely report OK by
// construction. Directly corrupting a live canonical event's recon_state
// (bypassing the matcher) must be detected and named.
func TestVerifyFullDetectsADivergence(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10)
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	var oneID string
	if err := pool.QueryRow(ctx, `SELECT canonical_id FROM canonical_event WHERE recon_state = 'matched' LIMIT 1`).Scan(&oneID); err != nil {
		t.Skip("no matched event to corrupt; nothing to test against")
	}
	// Directly force an already-matched event back to 'unresolved', bypassing
	// the matcher entirely — the kind of drift verify full exists to catch.
	// (Pending vs unresolved is deliberately normalised away by the
	// comparison, since which of those two a not-yet-matched event carries
	// depends on the clock rather than on the matcher; matched-vs-not is the
	// property that must never drift.)
	if _, err := pool.Exec(ctx, `UPDATE canonical_event SET recon_state = 'unresolved', expires_at = NULL WHERE canonical_id = $1`, oneID); err != nil {
		t.Fatal(err)
	}

	res, err := VerifyFull(ctx, pool, rules, testRuleVersion, "priya.ops", far)
	if err != nil {
		t.Fatalf("verify full: %v", err)
	}
	if res.OK {
		t.Fatal("verify full reported OK after a live row was corrupted out of band")
	}
	if res.FirstDivergence == "" {
		t.Error("verify full did not name a first-divergence canonical_id")
	}
}

// The audit chain that a full reconciliation writes must verify.
func TestReconciliationAuditChainVerifies(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10)
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	res, err := audit.Verify(ctx, pool, audit.GlobalChain)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("%s", res)
	}
	if n := count(t, ctx, pool, `SELECT count(*) FROM audit_log WHERE action = 'match.accepted'`); n == 0 {
		t.Error("no match.accepted audit rows were written")
	}
}

// Every unresolved subject carries a why-declined trace — the difference
// between an exception queue and a black box.
func TestEveryUnresolvedEventHasATrace(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rules := testRulesForDB()
	far := at.AddDate(0, 0, 10)
	if _, err := Reconcile(ctx, pool, rules, testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	untraced := count(t, ctx, pool, `
		SELECT count(*) FROM canonical_event ce
		WHERE ce.recon_state = 'unresolved'
		  AND NOT EXISTS (
			SELECT 1 FROM match_trace mt
			WHERE mt.subject_id IN (ce.canonical_id, coalesce(ce.business_event_id, ''))
		  )`)
	if untraced != 0 {
		t.Errorf("%d unresolved canonical events carry no trace at all", untraced)
	}
}
