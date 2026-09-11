package match

import (
	"sort"
	"testing"
	"time"

	"colending/internal/canonical"
)

// buildLevel4Examples derives labelled training pairs from real canonical
// events and the generator's own business_event_id linkage — never from
// generator ground truth, which brief §4 requires stay isolated from
// anything the reconciliation runtime reads. A positive example is two
// events from different sources sharing a business_event_id (a genuine
// cross-source relationship); a negative is a same-partner, cross-source
// pair from two different business events, capped so negatives do not
// swamp the (much rarer) positives.
func buildLevel4Examples(events []canonical.Event) []TrainingExample {
	byBusinessEvent := map[string][]canonical.Event{}
	for _, e := range events {
		if e.BusinessEventID != "" {
			byBusinessEvent[e.BusinessEventID] = append(byBusinessEvent[e.BusinessEventID], e)
		}
	}

	var examples []TrainingExample
	var beIDs []string
	for id := range byBusinessEvent {
		beIDs = append(beIDs, id)
	}
	sort.Strings(beIDs)

	for _, id := range beIDs {
		group := byBusinessEvent[id]
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				if group[i].Source == group[j].Source {
					continue
				}
				examples = append(examples, TrainingExample{
					Features: level4Features(group[i], group[j]), Label: 1.0,
				})
			}
		}
	}

	// Negatives: pair the first event of each business event with the first
	// event of a different-source kind from the *next* business event in
	// sorted order — deterministic, no randomness, and bounded to roughly
	// the same count as the positives so the model is not trained on a
	// wildly imbalanced set.
	negTarget := len(examples)
	negatives := 0
	for i := 0; i < len(beIDs) && negatives < negTarget; i++ {
		a := firstOf(byBusinessEvent[beIDs[i]])
		other := byBusinessEvent[beIDs[(i+1)%len(beIDs)]]
		for _, b := range other {
			if b.Source == a.Source {
				continue
			}
			examples = append(examples, TrainingExample{Features: level4Features(a, b), Label: 0.0})
			negatives++
			break
		}
	}

	return examples
}

func firstOf(events []canonical.Event) canonical.Event {
	best := events[0]
	for _, e := range events[1:] {
		if e.CanonicalID < best.CanonicalID {
			best = e
		}
	}
	return best
}

// TestTrainLevel4OnSeedA is brief §6 level 4's "logistic regression trained
// on Seed A ground truth only" — Seed A's canonical events and their own
// business_event_id linkage stand in for ground truth here (never the
// generator's separate ground-truth.jsonl, which this package must never
// import). The weights this test logs are what config/ruleset.baseline.yaml's
// matching.level4.weights were copied from.
func TestTrainLevel4OnSeedA(t *testing.T) {
	ctx, pool := testPool(t)
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	ingestAndCanonicalizeSeed(t, ctx, pool, at)

	rows, err := fetchCandidates(ctx, pool)
	if err != nil {
		t.Fatalf("fetching canonical events: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("no canonical events; this test would prove nothing")
	}

	examples := buildLevel4Examples(rows)
	var positives, negatives int
	for _, ex := range examples {
		if ex.Label >= 0.5 {
			positives++
		} else {
			negatives++
		}
	}
	if positives == 0 || negatives == 0 {
		t.Fatalf("training set is degenerate: %d positive, %d negative examples", positives, negatives)
	}
	t.Logf("training examples: %d positive, %d negative", positives, negatives)

	model := TrainLogisticRegression(examples, 500, 0.5)
	t.Logf("trained bias: %.6f", model.Bias)
	for _, f := range FeatureNames {
		t.Logf("trained weight[%s] = %.6f", f, model.Weights[f])
	}

	// Sanity: the trained model must separate the training population far
	// better than chance. This is not the brief §9 phase2 scorecard measure
	// (that is evaluated by internal/evaluate against a held-out seed) — it
	// is the minimum bar for "this training process produced something
	// meaningful" before the weights are ever copied into a ruleset file.
	eval := EvaluateModel(model, examples, 0.5)
	t.Logf("at threshold 0.5: precision=%.3f recall=%.3f (tp=%d fp=%d fn=%d tn=%d)",
		eval.Precision(), eval.Recall(), eval.TruePositives, eval.FalsePositives, eval.FalseNegatives, eval.TrueNegatives)
	if eval.Precision() < 0.8 {
		t.Errorf("precision = %.3f at threshold 0.5, want >= 0.8 — the trained model does not separate the classes well enough to trust", eval.Precision())
	}
	if eval.Recall() < 0.5 {
		t.Errorf("recall = %.3f at threshold 0.5, want >= 0.5", eval.Recall())
	}
}
