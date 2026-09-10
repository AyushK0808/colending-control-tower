package exception

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/authz"
	"colending/internal/canonical"
	"colending/internal/config"
	"colending/internal/contracts"
	"colending/internal/generator"
	"colending/internal/ingest"
	"colending/internal/match"
	"colending/internal/queue"
	"colending/internal/ruleset"
	"colending/internal/store"
)

// testPool opens a pool against the configured database, migrates it and
// clears every table this package's tests touch, skipping the test when no
// database is reachable.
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
		TRUNCATE close_blocking_item, close_run, exception_comment, exception_member, exception,
		         control_total_snapshot, match_trace, match_member, match_group, recon_run,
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

const testRuleVersion = "3333333333333333333333333333333333333333333333333333333333333333"

func testOwnership(t *testing.T) OwnershipTable {
	t.Helper()
	ot, err := LoadOwnership("../../config/ownership.yaml")
	if err != nil {
		t.Fatalf("loading config/ownership.yaml: %v", err)
	}
	return ot
}

func testClosePolicy(t *testing.T) ClosePolicy {
	t.Helper()
	cp, err := LoadClosePolicy("../../config/close-policy.yaml")
	if err != nil {
		t.Fatalf("loading config/close-policy.yaml: %v", err)
	}
	return cp
}

// seedUsers seeds the real operator directory from config/users.yaml, so
// tests exercise the same identities (priya.ops, anita.fin, vikram.fin, …)
// the demo and README describe.
func seedUsers(t *testing.T, ctx context.Context, pool *pgxpool.Pool) *authz.PostgresProvider {
	t.Helper()
	spec, err := authz.LoadUserFile("../../config/users.yaml")
	if err != nil {
		t.Fatalf("loading config/users.yaml: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE app_user CASCADE`); err != nil {
		t.Fatalf("truncating app_user: %v", err)
	}
	if _, err := authz.Seed(ctx, pool, spec, "test-setup", time.Now().UTC()); err != nil {
		t.Fatalf("seeding users: %v", err)
	}
	return authz.NewPostgresProvider(pool)
}

// ingestAndCanonicalizeSeed runs ingestion and canonicalisation over the
// committed seed-A generator config, mirroring internal/match's DB test
// helper, so classification is exercised over real, varied data.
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

func testRulesForDB() ruleset.Rules {
	return ruleset.Rules{
		Name: "test",
		Reconciliation: ruleset.Reconciliation{
			Timezone: "Asia/Kolkata", DailyCutoff: "18:00", GraceMinutes: 120,
		},
		Canonical: ruleset.Canonical{
			CustomerKeyFields: []string{"partner_code", "partner_loan_ref"},
			StatusMap: map[string]map[string]string{
				contracts.SourceOriginator: {"COMPLETED": "SUCCESS", "CANCELLED": "FAILED"},
				contracts.SourceLMS:        {"BOOKED": "SUCCESS", "CANCELLED": "FAILED"},
				contracts.SourceBank:       {"SETTLED": "SUCCESS", "REVERSED": "REVERSED"},
			},
		},
		Matching: ruleset.Matching{WindowDays: 0, MaxFanOut: 6, UnreferencedCorroborationMaxFanOut: 6},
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

// --- Exit gate: every §7 required field is non-null on a generated exception.

func TestSyncOpensExceptionsWithEveryRequiredField(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	far := at.AddDate(0, 0, 10)
	if _, err := match.Reconcile(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	rep, err := Sync(ctx, pool, testOwnership(t), testRuleVersion, "priya.ops", far)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if rep.Opened == 0 {
		t.Fatal("sync opened no exceptions on real generated data; this test would prove nothing")
	}

	list, err := List(ctx, pool, Filter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) == 0 {
		t.Fatal("no exceptions were listed")
	}
	for _, e := range list {
		if e.ExceptionID == "" {
			t.Error("exception_id is empty")
		}
		if e.Classification == "" {
			t.Errorf("%s: classification is empty", e.ExceptionID)
		}
		if e.PartnerCode == "" {
			t.Errorf("%s: partner_code is empty", e.ExceptionID)
		}
		if e.Currency == "" {
			t.Errorf("%s: currency is empty", e.ExceptionID)
		}
		if e.BusinessDate == "" {
			t.Errorf("%s: business_date is empty", e.ExceptionID)
		}
		if e.DetectedAt.IsZero() {
			t.Errorf("%s: detected_at is zero", e.ExceptionID)
		}
		if e.Priority == "" {
			t.Errorf("%s: priority is empty", e.ExceptionID)
		}
		if e.SLADueAt.IsZero() {
			t.Errorf("%s: sla_due_at is zero", e.ExceptionID)
		}
		if e.Evidence == nil {
			t.Errorf("%s: evidence is nil", e.ExceptionID)
		}
		if e.RuleOrModel == "" {
			t.Errorf("%s: rule_or_model is empty", e.ExceptionID)
		}
		if e.RuleVersion == "" {
			t.Errorf("%s: rule_version is empty", e.ExceptionID)
		}
		if e.Cause == "" {
			t.Errorf("%s: cause is empty", e.ExceptionID)
		}
		if e.CauseConfidence != CauseConfirmed && e.CauseConfidence != CauseInferred {
			t.Errorf("%s: cause_confidence is %q, want confirmed or inferred", e.ExceptionID, e.CauseConfidence)
		}
		if e.Owner == "" {
			t.Errorf("%s: owner is empty", e.ExceptionID)
		}
		if e.NextAction == "" {
			t.Errorf("%s: next_action is empty", e.ExceptionID)
		}
		if e.EscalationPath == "" {
			t.Errorf("%s: escalation_path is empty", e.ExceptionID)
		}
		if e.Status == "" {
			t.Errorf("%s: status is empty", e.ExceptionID)
		}
		if e.CreatedRunID == "" {
			t.Errorf("%s: created_run_id is empty", e.ExceptionID)
		}
		if e.CreatedAt.IsZero() {
			t.Errorf("%s: created_at is zero", e.ExceptionID)
		}
		if e.UpdatedAt.IsZero() {
			t.Errorf("%s: updated_at is zero", e.ExceptionID)
		}

		// Detail read: members, comments (possibly empty but never erroring)
		// and history must each be retrievable.
		full, err := Get(ctx, pool, e.ExceptionID)
		if err != nil {
			t.Fatalf("get %s: %v", e.ExceptionID, err)
		}
		if len(full.Members) == 0 {
			t.Errorf("%s: no affected source records/canonical events/batch recorded", e.ExceptionID)
		}
		if _, err := ListComments(ctx, pool, e.ExceptionID); err != nil {
			t.Errorf("%s: listing comments: %v", e.ExceptionID, err)
		}
		hist, err := ListHistory(ctx, pool, e.ExceptionID)
		if err != nil {
			t.Errorf("%s: listing history: %v", e.ExceptionID, err)
		}
		if len(hist) == 0 {
			t.Errorf("%s: no status/override history at all — even the opening transition is missing", e.ExceptionID)
		}
	}

	// No cause is over-claimed confirmed where the engine only inferred.
	var overclaimed int
	for _, e := range list {
		if e.Classification == ClassUnresolvedUnclassified && e.CauseConfidence != CauseInferred {
			overclaimed++
		}
	}
	if overclaimed > 0 {
		t.Errorf("%d unresolved_unclassified exceptions are labelled %q, want inferred — the engine has no proof, only absence of a match",
			overclaimed, CauseConfirmed)
	}
}

// Rerunning Sync over an unchanged unresolved set must open nothing new.
func TestSyncIsIdempotent(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)
	far := at.AddDate(0, 0, 10)
	if _, err := match.Reconcile(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	ownership := testOwnership(t)
	first, err := Sync(ctx, pool, ownership, testRuleVersion, "priya.ops", far)
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if first.Opened == 0 {
		t.Fatal("first sync opened nothing; this test would prove nothing")
	}

	exCount := count(t, ctx, pool, `SELECT count(*) FROM exception`)
	auditCount := count(t, ctx, pool, `SELECT count(*) FROM audit_log`)

	second, err := Sync(ctx, pool, ownership, testRuleVersion, "priya.ops", far.Add(time.Hour))
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if second.Opened != 0 {
		t.Errorf("rerun opened %d new exceptions, want 0", second.Opened)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM exception`); got != exCount {
		t.Errorf("exception row count moved from %d to %d on a rerun", exCount, got)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM audit_log`); got != auditCount {
		t.Errorf("audit_log row count moved from %d to %d on a rerun that opened nothing new", auditCount, got)
	}
}

// --- Threshold table: at, above and below the configured exposure threshold.

func mustSeedException(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id, classification, amount string, overridable bool, businessDate string) {
	t.Helper()
	now := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, `
		INSERT INTO exception
			(exception_id, classification, partner_code, amount, currency, business_date,
			 detected_at, priority, sla_due_at, evidence, rule_or_model, rule_version,
			 cause, cause_confidence, owner, next_action, escalation_path, status, overridable,
			 created_run_id, created_at, updated_at)
		VALUES ($1,$2,'P001',$3,'INR',$4,$5,'medium',$6,'{}'::jsonb,'test','` + testRuleVersion + `',
			'test fixture','inferred','Operations','review','Operations lead','open',$7,'test-run',$5,$5)`,
		id, classification, amount, businessDate, now, now.Add(24*time.Hour), overridable)
	if err != nil {
		t.Fatalf("seeding exception %s: %v", id, err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO exception_member (exception_id, member_type, member_id) VALUES ($1,'batch',$2)`, id, id); err != nil {
		t.Fatalf("seeding member for %s: %v", id, err)
	}
}

func TestOverrideThresholdTable(t *testing.T) {
	ctx, pool := testPool(t)
	users := seedUsers(t, ctx, pool)
	policy := testClosePolicy(t)
	now := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)

	t.Run("below threshold needs no approver", func(t *testing.T) {
		mustSeedException(t, ctx, pool, "ex-test-00000000001", string(ClassUnresolvedUnclassified), "50000.00", true, "2026-09-17")
		res, err := Override(ctx, pool, policy, users, "ex-test-00000000001", "priya.ops", "", "handled directly", now)
		if err != nil {
			t.Fatalf("override below threshold: %v", err)
		}
		if res.RequiredApprover {
			t.Error("below-threshold override reported RequiredApprover=true")
		}
	})

	t.Run("at threshold needs no approver", func(t *testing.T) {
		mustSeedException(t, ctx, pool, "ex-test-00000000002", string(ClassUnresolvedUnclassified), policy.OverrideApprovalThreshold.String(), true, "2026-09-17")
		res, err := Override(ctx, pool, policy, users, "ex-test-00000000002", "priya.ops", "", "at the line, no approver required", now)
		if err != nil {
			t.Fatalf("override at threshold: %v", err)
		}
		if res.RequiredApprover {
			t.Error("at-threshold override reported RequiredApprover=true; the rule is strictly-above")
		}
	})

	t.Run("above threshold without an approver is refused", func(t *testing.T) {
		mustSeedException(t, ctx, pool, "ex-test-00000000003", string(ClassUnresolvedUnclassified), "250000.00", true, "2026-09-17")
		_, err := Override(ctx, pool, policy, users, "ex-test-00000000003", "priya.ops", "", "no approver named", now)
		if err != ErrApproverRequired {
			t.Fatalf("override above threshold with no approver: got %v, want ErrApproverRequired", err)
		}
	})

	t.Run("above threshold with a distinct approver succeeds", func(t *testing.T) {
		mustSeedException(t, ctx, pool, "ex-test-00000000004", string(ClassUnresolvedUnclassified), "250000.00", true, "2026-09-17")
		res, err := Override(ctx, pool, policy, users, "ex-test-00000000004", "priya.ops", "anita.fin", "material exposure, approved", now)
		if err != nil {
			t.Fatalf("override above threshold with distinct approver: %v", err)
		}
		if !res.RequiredApprover {
			t.Error("above-threshold override reported RequiredApprover=false")
		}
		if res.ApproverUserID != "anita.fin" {
			t.Errorf("approver = %q, want anita.fin", res.ApproverUserID)
		}
	})

	t.Run("above threshold with an approver lacking permission is refused", func(t *testing.T) {
		mustSeedException(t, ctx, pool, "ex-test-00000000005", string(ClassUnresolvedUnclassified), "250000.00", true, "2026-09-17")
		_, err := Override(ctx, pool, policy, users, "ex-test-00000000005", "priya.ops", "rahul.ops", "wrong role named as approver", now)
		if err != ErrApproverLacksPermission {
			t.Fatalf("override with an operator named as approver: got %v, want ErrApproverLacksPermission", err)
		}
	})
}

// --- Self-approval is refused, and the refusal itself is audited.

func TestSelfApprovalRefusedAndAudited(t *testing.T) {
	ctx, pool := testPool(t)
	users := seedUsers(t, ctx, pool)
	policy := testClosePolicy(t)
	now := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)

	mustSeedException(t, ctx, pool, "ex-test-00000000006", string(ClassUnresolvedUnclassified), "250000.00", true, "2026-09-17")

	_, err := Override(ctx, pool, policy, users, "ex-test-00000000006", "anita.fin", "anita.fin", "trying to approve my own request", now)
	if err == nil {
		t.Fatal("self-approval was accepted; segregation of duties must refuse it")
	}
	var sod *authz.SelfApprovalError
	if !errors.As(err, &sod) {
		t.Fatalf("self-approval error is %T (%v), want *authz.SelfApprovalError", err, err)
	}

	// The exception must remain exactly where it was — not overridden.
	e, err := Get(ctx, pool, "ex-test-00000000006")
	if err != nil {
		t.Fatal(err)
	}
	if e.Status == StatusOverridden {
		t.Fatal("exception status moved to overridden despite the refused self-approval")
	}

	// The refusal itself must be audited — never silently dropped.
	n := count(t, ctx, pool, `
		SELECT count(*) FROM audit_log
		WHERE subject_type = 'exception' AND subject_id = 'ex-test-00000000006'
		  AND action = 'exception.override.self_approval_refused'`)
	if n == 0 {
		t.Fatal("the self-approval refusal was not written to the audit chain")
	}

	res, err := audit.Verify(ctx, pool, audit.GlobalChain)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("audit chain does not verify after a refused self-approval: %s", res)
	}
}

// --- Exit gate: a control-total mismatch produces a non-overridable HOLD.

func TestControlTotalMismatchProducesNonOverridableHold(t *testing.T) {
	ctx, pool := testPool(t)
	ownership := testOwnership(t)
	policy := testClosePolicy(t)
	now := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)

	seedControlTotalBreak(t, ctx, pool, "P001|originator|BATCH-CTM-1", "2026-09-17")

	rep, err := Sync(ctx, pool, ownership, testRuleVersion, "priya.ops", now)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if rep.ControlTotal == 0 {
		t.Fatal("sync opened no control-total-mismatch exception; this test would prove nothing")
	}

	list, err := List(ctx, pool, Filter{Classification: ClassControlTotalMismatch})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("%d control-total-mismatch exceptions, want 1", len(list))
	}
	ex := list[0]
	if ex.Owner != "Finance" {
		t.Errorf("owner = %q, want Finance (brief §7 ownership table)", ex.Owner)
	}
	if ex.Overridable {
		t.Fatal("control-total-mismatch exception is marked overridable; brief §7 requires it never to be")
	}
	if ex.CauseConfidence != CauseConfirmed {
		t.Errorf("cause_confidence = %q, want confirmed — the control equation failing is a database fact", ex.CauseConfidence)
	}

	users := seedUsers(t, ctx, pool)
	_, err = Override(ctx, pool, policy, users, ex.ExceptionID, "anita.fin", "vikram.fin", "attempting to override a control-total break", now)
	if err != ErrNotOverridable {
		t.Fatalf("override of a control-total-mismatch exception: got %v, want ErrNotOverridable", err)
	}
	n := count(t, ctx, pool, `
		SELECT count(*) FROM audit_log WHERE subject_type = 'exception' AND subject_id = $1
		  AND action = 'exception.override.refused_not_overridable'`, ex.ExceptionID)
	if n == 0 {
		t.Fatal("the not-overridable refusal was not audited")
	}

	dec, err := Close(ctx, pool, policy, testRuleVersion, "2026-09-17", "anita.fin", now)
	if err != nil {
		t.Fatalf("close: %v", err)
	}
	if dec.Decision != DecisionHold {
		t.Fatalf("close decision = %q, want hold", dec.Decision)
	}
	if len(dec.BlockingItems) != 1 || dec.BlockingItems[0].ExceptionID != ex.ExceptionID {
		t.Fatalf("blocking items = %+v, want exactly %s", dec.BlockingItems, ex.ExceptionID)
	}
	if dec.BlockingItems[0].Overridable {
		t.Error("blocking item reports overridable=true for a control-total mismatch")
	}
	if dec.BlockingTotal.IsZero() {
		t.Error("blocking total is zero; a hold must identify the blocking value")
	}
}

// seedControlTotalBreak writes the minimal FK chain (ingest_run, source_batch,
// recon_run) and a control_total_snapshot row with a deliberate, non-zero
// unaccounted count/total — simulating M5's control equation failing to
// balance for one batch, without needing to fabricate the whole ingest and
// reconciliation pipeline to provoke a genuine break.
func seedControlTotalBreak(t *testing.T, ctx context.Context, pool *pgxpool.Pool, batchKey, businessDate string) {
	t.Helper()
	runID := "ingest-test-run"
	if _, err := pool.Exec(ctx, `
		INSERT INTO ingest_run (run_id, started_at, actor, source_dir, contract_hash, rule_version, transport)
		VALUES ($1, now(), 'test-setup', 'testdata', $2, $2, 'inprocess')`, runID, testRuleVersion); err != nil {
		t.Fatalf("seeding ingest_run: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO source_batch
			(batch_key, batch_id, partner_code, source_system, business_date,
			 received_count, received_total, accepted_count, accepted_total, quarantined_count,
			 declared_count, declared_total, control_total_assertable, control_total_ok,
			 sealed, sealed_at, ingest_run_id)
		VALUES ($1, 'BATCH-CTM-1', 'P001', 'originator', $2,
		        10, '100000.00', 10, '100000.00', 0,
		        10, '100000.00', true, true,
		        true, now(), $3)`, batchKey, businessDate, runID); err != nil {
		t.Fatalf("seeding source_batch: %v", err)
	}
	reconRunID := "recon-test-run"
	if _, err := pool.Exec(ctx, `
		INSERT INTO recon_run (run_id, started_at, finished_at, actor, business_date, rule_version)
		VALUES ($1, now(), now(), 'test-setup', $2, $3)`, reconRunID, businessDate, testRuleVersion); err != nil {
		t.Fatalf("seeding recon_run: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO control_total_snapshot
			(batch_key, match_run_id, accepted_count, accepted_total, quarantined_count,
			 matched_count, matched_total, pending_count, pending_total, unresolved_count, unresolved_total,
			 reversal_count, reversal_total, unaccounted_count, unaccounted_total, snapshotted_at)
		VALUES ($1, $2, 10, '100000.00', 0,
		        7, '70000.00', 0, '0.00', 3, '30000.00',
		        0, '0.00', 1, '15000.00', now())`, batchKey, reconRunID); err != nil {
		t.Fatalf("seeding control_total_snapshot: %v", err)
	}
}

// --- Close is a reproducible close-or-hold decision: same inputs -> same
// close_id -> provable no-op rerun.

func TestCloseIsIdempotentSameInputsSameCloseID(t *testing.T) {
	ctx, pool := testPool(t)
	policy := testClosePolicy(t)
	now := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)

	mustSeedException(t, ctx, pool, "ex-test-00000000007", string(ClassUnresolvedUnclassified), "10000.00", true, "2026-09-18")

	first, err := Close(ctx, pool, policy, testRuleVersion, "2026-09-18", "anita.fin", now)
	if err != nil {
		t.Fatalf("first close: %v", err)
	}
	if first.NoOp {
		t.Fatal("first close reported NoOp=true")
	}
	if first.Decision != DecisionHold {
		t.Fatalf("decision = %q, want hold (one open blocking exception)", first.Decision)
	}

	closeRunCount := count(t, ctx, pool, `SELECT count(*) FROM close_run`)
	decidedAuditCount := count(t, ctx, pool, `SELECT count(*) FROM audit_log WHERE action = 'close.decided'`)

	second, err := Close(ctx, pool, policy, testRuleVersion, "2026-09-18", "anita.fin", now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second close: %v", err)
	}
	if second.CloseID != first.CloseID {
		t.Fatalf("close_id changed on a rerun with unchanged inputs: %s -> %s", first.CloseID, second.CloseID)
	}
	if !second.NoOp {
		t.Error("second close with unchanged inputs did not report NoOp=true")
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM close_run`); got != closeRunCount {
		t.Errorf("close_run row count moved from %d to %d on a rerun", closeRunCount, got)
	}
	if got := count(t, ctx, pool, `SELECT count(*) FROM audit_log WHERE action = 'close.decided'`); got != decidedAuditCount {
		t.Errorf("close.decided audit rows moved from %d to %d on a rerun", decidedAuditCount, got)
	}

	// Resolving the blocking exception changes the evidence, so the next
	// close decision is a genuinely new one — a different close_id, not a
	// duplicate of the held decision.
	if err := Resolve(ctx, pool, "ex-test-00000000007", "anita.fin", "counterpart arrived", now.Add(2*time.Hour)); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	third, err := Close(ctx, pool, policy, testRuleVersion, "2026-09-18", "anita.fin", now.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("third close: %v", err)
	}
	if third.CloseID == first.CloseID {
		t.Error("close_id did not change after the blocking exception was resolved")
	}
	if third.Decision != DecisionClose {
		t.Fatalf("decision after resolving the only blocking exception = %q, want close", third.Decision)
	}
}

// A comment is a first-class, required field (brief §7). It must be
// retrievable through the same exception it was left on.
func TestExceptionComments(t *testing.T) {
	ctx, pool := testPool(t)
	now := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	mustSeedException(t, ctx, pool, "ex-test-00000000008", string(ClassUnresolvedUnclassified), "1000.00", true, "2026-09-17")

	c, err := AddComment(ctx, pool, "ex-test-00000000008", "priya.ops", "checked with the partner, awaiting confirmation", "s3://evidence/case-42.pdf", now)
	if err != nil {
		t.Fatalf("add comment: %v", err)
	}
	if c.CommentID == 0 {
		t.Error("comment_id is zero")
	}

	comments, err := ListComments(ctx, pool, "ex-test-00000000008")
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Fatalf("%d comments, want 1", len(comments))
	}
	if !strings.Contains(comments[0].Body, "partner") {
		t.Errorf("comment body = %q", comments[0].Body)
	}
	if comments[0].AttachmentRef == "" {
		t.Error("attachment_ref was not preserved")
	}
}
