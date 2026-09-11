package exception

import (
	"os"
	"strings"
	"testing"
	"time"

	"colending/internal/match"
	"colending/internal/priority"
)

// TestRankedQueueReordersOnWeightChangeAndReconcilesToTrends runs the M13
// exit gates over real generated data: the queue is ranked by the committed
// model; the same queue under a one-weight edit is ranked differently, with
// no code change; every adjacent pair is explainable; and partner trends
// sum back exactly to the queue they summarise.
func TestRankedQueueReordersOnWeightChangeAndReconcilesToTrends(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)
	far := at.AddDate(0, 0, 10)
	if _, err := match.Reconcile(ctx, pool, testRulesForDB(), testRuleVersion, "priya.ops", nil, far); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if _, err := Sync(ctx, pool, testOwnership(t), testRuleVersion, "priya.ops", far); err != nil {
		t.Fatalf("sync: %v", err)
	}
	policy := testClosePolicy(t)

	raw, err := os.ReadFile("../../config/priority.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := priority.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	now := far.Add(30 * time.Hour)

	ranked, err := ListRanked(ctx, pool, Filter{}, cfg, policy, now)
	if err != nil {
		t.Fatalf("ListRanked: %v", err)
	}
	if len(ranked) < 3 {
		t.Fatalf("only %d exceptions; this test needs a real queue", len(ranked))
	}
	for i := 1; i < len(ranked); i++ {
		if ranked[i].Ranking.Score > ranked[i-1].Ranking.Score {
			t.Fatalf("queue not in descending score order at %d", i)
		}
	}
	// The Phase 1 band is untouched by the Phase 2 model.
	for _, r := range ranked {
		if r.Priority == "" {
			t.Fatalf("%s lost its Phase 1 priority band", r.ExceptionID)
		}
		if r.Ranking.ConfigHash != cfg.Hash {
			t.Fatalf("%s scored under a different config", r.ExceptionID)
		}
	}

	// Recurrence is a real signal on this data: at least one partner
	// produced the same class more than once.
	sawRecurrence := false
	for _, r := range ranked {
		for _, f := range r.Ranking.Factors {
			if f.Name == "recurrence" && f.Scaled > 0 {
				sawRecurrence = true
			}
		}
	}
	if !sawRecurrence {
		t.Fatalf("no exception scored any recurrence; RecurrenceCounts is not feeding the model")
	}

	// One weight changed: value from 0.30 to 0.00. The order must change.
	edited := strings.Replace(string(raw), "value: 0.30", "value: 0.00", 1)
	cfg2, err := priority.Parse([]byte(edited))
	if err != nil {
		t.Fatal(err)
	}
	ranked2, err := ListRanked(ctx, pool, Filter{}, cfg2, policy, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(ranked2) != len(ranked) {
		t.Fatalf("the queue changed size under a weight edit: %d vs %d", len(ranked2), len(ranked))
	}
	same := true
	for i := range ranked {
		if ranked[i].ExceptionID != ranked2[i].ExceptionID {
			same = false
			break
		}
	}
	if same {
		t.Fatalf("removing the value weight left the order unchanged — the model is not driving the order")
	}

	// Every adjacent pair explains itself, and the explanation agrees with
	// the order it explains.
	for i := 1; i < len(ranked); i++ {
		cmp, err := Compare(ctx, pool, ranked[i-1].ExceptionID, ranked[i].ExceptionID, cfg, policy, now)
		if err != nil {
			t.Fatalf("Compare: %v", err)
		}
		if cmp.Delta < 0 {
			t.Fatalf("Compare says %s is below %s but the queue has it above", cmp.Above, cmp.Below)
		}
		if len(cmp.ByFactor) != len(priority.Factors) || cmp.Summary == "" {
			t.Fatalf("incomplete comparison: %+v", cmp)
		}
	}

	// Partner trends reconcile exactly to the queue.
	trends, err := PartnerTrends(ctx, pool, policy)
	if err != nil {
		t.Fatalf("PartnerTrends: %v", err)
	}
	total, open := 0, 0
	for _, tr := range trends {
		total += tr.Total
		open += tr.Open
		byClass := 0
		for _, c := range tr.ByClass {
			byClass += c.Total
		}
		byDate := 0
		for _, d := range tr.ByDate {
			byDate += d.Count
		}
		if byClass != tr.Total || byDate != tr.Total {
			t.Fatalf("%s: by_classification (%d) and by_business_date (%d) must both sum to total (%d)", tr.Partner, byClass, byDate, tr.Total)
		}
		for _, c := range tr.ByClass {
			if c.Total >= repeatThreshold {
				found := false
				for _, r := range tr.Repeat {
					if r == c.Classification {
						found = true
					}
				}
				if !found {
					t.Fatalf("%s: %s occurs %d times but is not listed as a repeat", tr.Partner, c.Classification, c.Total)
				}
			}
		}
	}
	if total != len(ranked) {
		t.Fatalf("trends total %d, queue has %d", total, len(ranked))
	}
	wantOpen := 0
	for _, r := range ranked {
		if policy.IsBlocking(r.Status) {
			wantOpen++
		}
	}
	if open != wantOpen {
		t.Fatalf("trends open %d, queue has %d blocking", open, wantOpen)
	}
	if len(trends) > 1 && trends[0].Open < trends[1].Open {
		t.Fatalf("trends must list the worst partner first")
	}
}
