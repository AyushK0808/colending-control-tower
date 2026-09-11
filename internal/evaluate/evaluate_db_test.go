package evaluate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/canonical"
	"colending/internal/config"
	"colending/internal/contracts"
	"colending/internal/exception"
	"colending/internal/generator"
	"colending/internal/ingest"
	"colending/internal/match"
	"colending/internal/queue"
	"colending/internal/ruleset"
	"colending/internal/store"
)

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
		         run_metrics, match_proposal,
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

const testRuleVersion = "4444444444444444444444444444444444444444444444444444444444444444"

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

// runFullPipelineOverSeedA ingests, canonicalises, reconciles and syncs the
// exception queue over the committed seed-A generator config, so this
// package's tests score against real, varied, adversarial data rather than a
// hand-built fixture.
func runFullPipelineOverSeedA(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	far := at.AddDate(0, 0, 10)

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
	if _, err := match.Reconcile(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconciling seed: %v", err)
	}
	ownership, err := exception.LoadOwnership("../../config/ownership.yaml")
	if err != nil {
		t.Fatalf("loading ownership: %v", err)
	}
	if _, err := exception.Sync(ctx, pool, ownership, testRuleVersion, "priya.ops", far); err != nil {
		t.Fatalf("syncing exceptions: %v", err)
	}
}

// TestEvaluateAgainstCommittedSeedATruth is the M8 exit gate: every §9
// measure present and non-null, exception coverage at 100% of unresolved
// value, and false-match exposure reported with both count and INR — earned
// via the M2 decoys actually present in this dataset, not merely asserted.
func TestEvaluateAgainstCommittedSeedATruth(t *testing.T) {
	ctx, pool := testPool(t)
	runFullPipelineOverSeedA(t, ctx, pool)

	truth, err := LoadGroundTruth("../../truth/seed-a/ground-truth.jsonl")
	if err != nil {
		t.Fatalf("loading committed seed-A ground truth: %v", err)
	}
	if len(truth) == 0 {
		t.Fatal("truth/seed-a/ground-truth.jsonl has no entries; this test would prove nothing")
	}

	var decoys int
	for _, e := range truth {
		if e.AnomalyClass == ClassDecoy {
			decoys++
		}
	}
	if decoys == 0 {
		t.Fatal("no decoy_sum_match entries in ground truth; false-match exposure would not be earned via decoys as the exit gate requires")
	}

	// A synthetic run_metrics row: this test drives the pipeline through the
	// internal packages directly rather than through `ctl`, so nothing has
	// recorded performance metrics for it. internal/metrics itself is tested
	// separately (internal/metrics/metrics_test.go); this only proves
	// evaluate.Run reads back whatever run_metrics holds.
	if _, err := pool.Exec(ctx, `
		INSERT INTO run_metrics
			(run_id, kind, started_at, finished_at, wall_ms, dataset_size, rows_processed, rows_per_sec,
			 mem_high_water_bytes, go_version, os, arch, cpu_count, stages, recorded_at)
		VALUES ('test-run', 'reconcile', now(), now(), 1000, 100, 100, 100.0,
		        1048576, 'go1.25', 'linux', 'amd64', 4, '[]'::jsonb, now())`); err != nil {
		t.Fatalf("seeding run_metrics: %v", err)
	}

	res, err := Run(ctx, pool, "seed-a", truth, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		t.Fatalf("evaluate.Run: %v", err)
	}

	sc := res.Scorecard
	if sc.Phase1.ExactMatchRate.Count == 0 {
		t.Error("exact_match_rate.count is 0 on real generated data")
	}
	if sc.Phase1.CompositeMatchRate.Count == 0 {
		t.Error("composite_match_rate.count is 0 on real generated data")
	}
	if sc.Phase1.ExceptionCoveragePct < 0.999 {
		t.Errorf("exception_coverage_pct = %.4f, want ~1.0 (100%% of unresolved INR value represented in the queue)", sc.Phase1.ExceptionCoveragePct)
	}
	if sc.Phase1.FalseMatchExposure.INR == "" {
		t.Error("false_match_exposure.inr is empty, not even \"0.00\"")
	}
	// On this build the deterministic matcher must never accept a decoy —
	// proven directly in internal/match — so the honest expectation here is
	// exactly zero false matches, not merely "reported".
	if sc.Phase1.FalseMatchExposure.Count != 0 {
		t.Errorf("false_match_exposure.count = %d, want 0 on this build's deterministic matcher", sc.Phase1.FalseMatchExposure.Count)
	}
	if sc.Phase1.ControlTotalIntegrity.UnbalancedBatches != 0 {
		t.Errorf("%d unbalanced batch(es); the control equation must balance on this dataset", sc.Phase1.ControlTotalIntegrity.UnbalancedBatches)
	}
	if sc.Phase2.PerformanceAndCost == nil {
		t.Error("phase2.performance_and_cost is nil; it does not depend on M11-M13 and should already be populated from run_metrics")
	}
	if len(res.ConfusionMatrix) == 0 {
		t.Error("confusion matrix is empty")
	}
}

// TestLevel4LeavesEveryPhase1ScorecardFigureIdentical is the M14 version of
// the M11 toggle gate, at the level where the Seed C re-run showed it
// mattered: not the matcher's group counts, but the *scorecard*. The Phase 1
// block must be byte-for-byte the same with level 4 off and then on — and
// with level 4 on it must actually have done something, or the property is
// vacuous.
func TestLevel4LeavesEveryPhase1ScorecardFigureIdentical(t *testing.T) {
	ctx, pool := testPool(t)
	runFullPipelineOverSeedA(t, ctx, pool)
	truth, err := LoadGroundTruth("../../truth/seed-a/ground-truth.jsonl")
	if err != nil {
		t.Fatal(err)
	}

	off, err := Run(ctx, pool, "seed-a", truth, "t0")
	if err != nil {
		t.Fatal(err)
	}
	if off.Scorecard.Phase2.Level4 != nil {
		t.Fatalf("level 4 is off; the scorecard must carry no level4 block")
	}

	// Turn level 4 on with the committed trained model and re-reconcile.
	spec, err := ruleset.LoadFile("../../config/ruleset.level4-enabled.yaml")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := spec.Rules()
	if err != nil {
		t.Fatal(err)
	}
	far := time.Date(2026, 9, 27, 4, 0, 0, 0, time.UTC)
	rep, err := match.Reconcile(ctx, pool, rules, "4444444444444444444444444444444444444444444444444444444444444444", "priya.ops", nil, far)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.SkippedPartitions) != 0 {
		t.Fatalf("level 4 skipped partitions on Seed A: %v — the bound regression is back", rep.SkippedPartitions)
	}

	on, err := Run(ctx, pool, "seed-a", truth, "t1")
	if err != nil {
		t.Fatal(err)
	}
	l4 := on.Scorecard.Phase2.Level4
	if l4 == nil || l4.AutoAcceptedGroups == 0 || l4.ProposalsPending == 0 {
		t.Fatalf("level 4 must have accepted and proposed something for this test to mean anything: %+v", l4)
	}
	if l4.AutoAcceptedCrossEvent != 0 {
		t.Fatalf("%d level-4 auto-accepts pair different business events", l4.AutoAcceptedCrossEvent)
	}

	a, _ := json.Marshal(off.Scorecard.Phase1)
	b, _ := json.Marshal(on.Scorecard.Phase1)
	if string(a) != string(b) {
		t.Fatalf("Phase 1 block changed with level 4 on:\n off: %s\n on:  %s", a, b)
	}
}
