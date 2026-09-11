package priority

import (
	"os"
	"strings"
	"testing"
	"time"

	"colending/internal/money"
)

func loadCommitted(t *testing.T) (Config, []byte) {
	t.Helper()
	raw, err := os.ReadFile("../../config/priority.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatalf("committed config/priority.yaml does not parse: %v", err)
	}
	return cfg, raw
}

func amt(t *testing.T, s string) money.Amount {
	t.Helper()
	a, err := money.ParseDecimal(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

var now = time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)

// Two exceptions built to disagree: one is large, young and overridable;
// the other is small, old, past SLA, and cannot be overridden.
func twoRows(t *testing.T) (Inputs, Inputs) {
	big := Inputs{
		ExceptionID: "big-young", Classification: "amount_or_allocation_mismatch",
		Amount: amt(t, "900000.00"), DetectedAt: now.Add(-1 * time.Hour), SLADueAt: now.Add(23 * time.Hour),
		Blocking: true, Overridable: true, Recurrence: 1,
	}
	small := Inputs{
		ExceptionID: "small-old", Classification: "control_total_mismatch",
		Amount: amt(t, "500.00"), DetectedAt: now.Add(-60 * time.Hour), SLADueAt: now.Add(-36 * time.Hour),
		Blocking: true, Overridable: false, Recurrence: 6,
	}
	return big, small
}

func TestCommittedConfigParsesAndCoversEveryClassification(t *testing.T) {
	cfg, _ := loadCommitted(t)
	if cfg.Hash == "" || len(cfg.Hash) != 64 {
		t.Fatalf("config must be hashed: %q", cfg.Hash)
	}
	classes := []string{
		"missing_or_malformed_partner_event", "duplicate_business_event", "amount_or_allocation_mismatch",
		"status_mismatch", "orphan_reversal", "schema_or_contract_breach", "control_total_mismatch", "unresolved_unclassified",
	}
	for _, c := range classes {
		if _, ok := cfg.CustomerImpact[c]; !ok {
			t.Errorf("customer_impact has no entry for %s", c)
		}
		if _, ok := cfg.RegulatoryRelevance[c]; !ok {
			t.Errorf("regulatory_relevance has no entry for %s", c)
		}
	}
}

func TestEveryFactorContributesAndBreakdownSumsToScore(t *testing.T) {
	cfg, _ := loadCommitted(t)
	big, _ := twoRows(t)
	ex := Score(cfg, big, now)
	if len(ex.Factors) != len(Factors) {
		t.Fatalf("breakdown has %d factors, want %d", len(ex.Factors), len(Factors))
	}
	sum := 0.0
	for i, f := range ex.Factors {
		if f.Name != Factors[i] {
			t.Fatalf("factor %d is %s, want %s (order must be stable for display)", i, f.Name, Factors[i])
		}
		if f.Scaled < 0 || f.Scaled > 1 {
			t.Fatalf("%s scaled to %v, outside [0,1]", f.Name, f.Scaled)
		}
		sum += f.Contribution
	}
	if diff := sum - ex.Score; diff > 1e-12 || diff < -1e-12 {
		t.Fatalf("contributions sum to %v, score is %v", sum, ex.Score)
	}
	if ex.Share <= 0 || ex.Share > 1 {
		t.Fatalf("share = %v", ex.Share)
	}
}

// TestChangingOneWeightReordersTheQueueWithNoCodeChange is M13's first
// exit gate, literally: the same two exceptions, the same code, two
// config files that differ in one weight, opposite orders — and the
// explanation names the factor that flipped.
func TestChangingOneWeightReordersTheQueueWithNoCodeChange(t *testing.T) {
	cfg, raw := loadCommitted(t)
	big, small := twoRows(t)

	// Under the committed weights value dominates: the big young one leads.
	a, b := Score(cfg, big, now), Score(cfg, small, now)
	if a.Score <= b.Score {
		t.Fatalf("under the committed weights expected %s above %s (%.4f vs %.4f)", big.ExceptionID, small.ExceptionID, a.Score, b.Score)
	}

	// Same file, one weight changed: value 0.30 -> 0.02.
	edited := strings.Replace(string(raw), "value: 0.30", "value: 0.02", 1)
	if edited == string(raw) {
		t.Fatalf("test assumes config/priority.yaml carries `value: 0.30`; update the anchor")
	}
	cfg2, err := Parse([]byte(edited))
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.Hash == cfg.Hash {
		t.Fatalf("a changed file must hash differently")
	}
	a2, b2 := Score(cfg2, big, now), Score(cfg2, small, now)
	if a2.Score >= b2.Score {
		t.Fatalf("with value de-weighted expected %s above %s (%.4f vs %.4f)", small.ExceptionID, big.ExceptionID, b2.Score, a2.Score)
	}

	// Rank agrees with the pairwise scores.
	list := []Explanation{a2, b2}
	Rank(list)
	if list[0].ExceptionID != small.ExceptionID {
		t.Fatalf("Rank put %s first", list[0].ExceptionID)
	}

	// And the explanation reflects the change: comparing big to small under
	// the edited config, the value factor is no longer the top driver.
	cmp := Compare(a, b)
	if cmp.Delta <= 0 || cmp.ByFactor[0].Name != "value" {
		t.Fatalf("under committed weights the driver should be value: %+v", cmp.Summary)
	}
	cmp2 := Compare(a2, b2)
	if cmp2.Delta >= 0 || cmp2.ByFactor[0].Name == "value" {
		t.Fatalf("after de-weighting value it must not be the top driver: %s", cmp2.Summary)
	}
	if !strings.Contains(cmp2.Summary, "ranks below") {
		t.Fatalf("summary must say the direction honestly: %s", cmp2.Summary)
	}
}

// TestAdjacentRowsAreExplainedRelativeToEachOther is the second exit gate.
func TestAdjacentRowsAreExplainedRelativeToEachOther(t *testing.T) {
	cfg, _ := loadCommitted(t)
	big, small := twoRows(t)
	a, b := Score(cfg, big, now), Score(cfg, small, now)
	cmp := Compare(a, b)

	if cmp.Above != a.ExceptionID || cmp.Below != b.ExceptionID {
		t.Fatalf("%+v", cmp)
	}
	if len(cmp.ByFactor) != len(Factors) {
		t.Fatalf("every factor must appear in the comparison")
	}
	sum := 0.0
	for _, d := range cmp.ByFactor {
		sum += d.Contribution
	}
	if diff := sum - cmp.Delta; diff > 1e-12 || diff < -1e-12 {
		t.Fatalf("per-factor deltas sum to %v, total delta is %v", sum, cmp.Delta)
	}
	// Sorted by magnitude, so the first entry is the story.
	for i := 1; i < len(cmp.ByFactor); i++ {
		if absf(cmp.ByFactor[i].Contribution) > absf(cmp.ByFactor[i-1].Contribution) {
			t.Fatalf("by_factor is not sorted by magnitude at %d", i)
		}
	}
	// The small old one wins on age (SLA breached), close dependency (not
	// overridable), recurrence and regulatory relevance — and each of those
	// shows as a negative delta for the big one.
	byName := map[string]Delta{}
	for _, d := range cmp.ByFactor {
		byName[d.Name] = d
	}
	for _, f := range []string{"age", "close_dependency", "recurrence", "regulatory_relevance"} {
		if byName[f].Contribution >= 0 {
			t.Errorf("%s should favour %s: %+v", f, small.ExceptionID, byName[f])
		}
	}
	if !strings.Contains(byName["age"].BelowRaw, "SLA breached") {
		t.Errorf("age raw should say the SLA is breached: %q", byName["age"].BelowRaw)
	}
	if byName["close_dependency"].BelowRaw != "blocking, not overridable" {
		t.Errorf("close_dependency raw = %q", byName["close_dependency"].BelowRaw)
	}
}

func TestScalingRules(t *testing.T) {
	cfg, _ := loadCommitted(t)
	base := Inputs{ExceptionID: "x", Classification: "status_mismatch", Amount: amt(t, "0.00"),
		DetectedAt: now, SLADueAt: now.Add(time.Hour), Blocking: true, Overridable: true, Recurrence: 1}
	factor := func(in Inputs, name string) Factor {
		for _, f := range Score(cfg, in, now).Factors {
			if f.Name == name {
				return f
			}
		}
		t.Fatalf("no factor %s", name)
		return Factor{}
	}

	// value caps at 1 and is symmetric in sign.
	in := base
	in.Amount = amt(t, "-5000000.00")
	if f := factor(in, "value"); f.Scaled != 1 {
		t.Errorf("value above cap should be 1, got %v", f.Scaled)
	}
	// age: zero when fresh, floored at sla_breach_floor once breached.
	if f := factor(base, "age"); f.Scaled != 0 {
		t.Errorf("fresh age should be 0, got %v", f.Scaled)
	}
	in = base
	in.SLADueAt = now.Add(-time.Minute)
	if f := factor(in, "age"); f.Scaled != cfg.SLABreachFloor {
		t.Errorf("breached-but-young age should floor at %v, got %v", cfg.SLABreachFloor, f.Scaled)
	}
	// recurrence: first occurrence is 0, caps at 1.
	if f := factor(base, "recurrence"); f.Scaled != 0 {
		t.Errorf("first occurrence should be 0, got %v", f.Scaled)
	}
	in = base
	in.Recurrence = 1000
	if f := factor(in, "recurrence"); f.Scaled != 1 {
		t.Errorf("recurrence above cap should be 1, got %v", f.Scaled)
	}
	// close dependency: released once not blocking.
	in = base
	in.Blocking = false
	if f := factor(in, "close_dependency"); f.Scaled != cfg.CloseReleased || f.Raw != "released" {
		t.Errorf("released: %+v", f)
	}
}

func TestConfigValidation(t *testing.T) {
	_, raw := loadCommitted(t)
	cases := map[string][2]string{
		"missing factor":      {"  recurrence: 0.10", "  # recurrence omitted"},
		"unknown factor":      {"  recurrence: 0.10", "  recurrence: 0.10\n  vibes: 0.5"},
		"negative weight":     {"value: 0.30", "value: -0.30"},
		"bad cap":             {`value_cap_inr: "1000000.00"`, `value_cap_inr: "0.00"`},
		"impact out of range": {"duplicate_business_event: 1.0            # a borrower", "duplicate_business_event: 1.5            # a borrower"},
		"unknown key":         {"name: priority-baseline", "name: priority-baseline\nextra: 1"},
	}
	for name, c := range cases {
		edited := strings.Replace(string(raw), c[0], c[1], 1)
		if edited == string(raw) {
			t.Fatalf("%s: anchor %q not found", name, c[0])
		}
		if _, err := Parse([]byte(edited)); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}
