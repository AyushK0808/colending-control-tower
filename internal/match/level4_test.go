package match

import (
	"testing"
	"time"

	"colending/internal/canonical"
	"colending/internal/money"
	"colending/internal/ruleset"
)

func mustAmount(t *testing.T, s string) money.Amount {
	t.Helper()
	a, err := money.ParseDecimal(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// twoUnresolvedCandidates builds an originator/bank pair with no shared
// business_event_id — so levels 1-3 can never match them — but with close
// enough amount, date, partner and reference for a trained model to
// plausibly propose or accept them at level 4.
func twoUnresolvedCandidates(t *testing.T) []canonical.Event {
	t.Helper()
	return []canonical.Event{
		{
			CanonicalID: "aaaaaaaaaaaaaaaaaaaa", SourceRecordID: 1,
			Partner: "P001", Source: "originator", EventType: "disbursement",
			BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 10, 0, 0, 0, time.UTC),
			Amount: mustAmount(t, "100000.00"), Currency: "INR",
			SourceStatus: "COMPLETED", CanonicalStatus: "SUCCESS",
			ExternalRef: "INSTR-ABC123", CounterpartyRef: "LN-9988",
			RawLocation: "test:1", PayloadHash: "h1", BatchKey: "b1",
		},
		{
			CanonicalID: "bbbbbbbbbbbbbbbbbbbb", SourceRecordID: 2,
			Partner: "P001", Source: "bank", EventType: "disbursement",
			BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 11, 0, 0, 0, time.UTC),
			Amount: mustAmount(t, "100000.00"), Currency: "INR",
			SourceStatus: "SETTLED", CanonicalStatus: "SUCCESS",
			ExternalRef: "TXN-ABC123", CounterpartyRef: "",
			RawLocation: "test:2", PayloadHash: "h2", BatchKey: "b1",
		},
	}
}

func testLevel4Rules(t *testing.T, enabled bool, accept, propose float64) ruleset.Rules {
	r := testRulesForDB()
	r.Matching.Level4 = ruleset.Level4Config{
		Enabled: enabled, AcceptThreshold: accept, ProposeThreshold: propose,
		Weights: map[string]float64{
			"amount_delta_scaled": -10, "date_delta_scaled": -1, "partner_match": 3,
			"jaro_winkler_ref": 5, "normalised_ref_equal": 0, "status_compatible": 2,
		},
		Bias: -2,
	}
	return r
}

// far is well past every timing grace window, so anything not matched by
// L1-L3 is finalised unresolved before level 4 even runs.
var farClock = time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)

func TestLevel4DisabledByDefaultProducesNoProposalsOrGroups(t *testing.T) {
	events := twoUnresolvedCandidates(t)
	rules := testRulesForDB() // zero-value Level4: Enabled = false

	res, err := Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range res.Groups {
		if g.Level == LevelProbable {
			t.Fatalf("a level-4 group was formed with level4 disabled: %+v", g)
		}
	}
	if len(res.Proposals) != 0 {
		t.Fatalf("%d proposals were written with level4 disabled, want 0", len(res.Proposals))
	}
	if len(res.Unresolved) != 2 {
		t.Fatalf("%d unresolved, want 2 (both candidates, untouched)", len(res.Unresolved))
	}
}

// TestBelowThresholdProposalNeverReachesMatchMember is the M11 exit gate's
// property test at the pure-function level: a pair scoring in the propose
// band produces a Proposal, and that proposal is categorically a different
// slice from Groups — persistGroups (the only writer of match_member) never
// even sees it.
func TestBelowThresholdProposalNeverReachesMatchMember(t *testing.T) {
	events := twoUnresolvedCandidates(t)
	// accept_threshold set high enough that this pair's score lands in the
	// propose band, not the accept band.
	rules := testLevel4Rules(t, true, 0.9999999, 0.01)

	res, err := Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Proposals) != 1 {
		t.Fatalf("%d proposals, want exactly 1", len(res.Proposals))
	}
	for _, g := range res.Groups {
		if g.Level == LevelProbable {
			t.Fatalf("a level-4 group was formed even though the pair scored below accept_threshold: %+v", g)
		}
	}
	// The proposed pair must still be unresolved — level 4 never silently
	// removes it from the unresolved set just because it was proposed.
	found := false
	for _, u := range res.Unresolved {
		if u.CanonicalID == "aaaaaaaaaaaaaaaaaaaa" || u.CanonicalID == "bbbbbbbbbbbbbbbbbbbb" {
			found = true
		}
	}
	if !found {
		t.Fatal("the proposed pair is no longer in the unresolved set; a mere proposal must not remove it")
	}
}

func TestAboveAcceptThresholdAutoAcceptsTaggedLevel4(t *testing.T) {
	events := twoUnresolvedCandidates(t)
	rules := testLevel4Rules(t, true, 0.5, 0.3)

	res, err := Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	var found *Group
	for i := range res.Groups {
		if res.Groups[i].Level == LevelProbable {
			found = &res.Groups[i]
		}
	}
	if found == nil {
		t.Fatal("no L4_PROBABLE group was formed even though the pair should score above accept_threshold")
	}
	if len(found.Members) != 2 {
		t.Fatalf("%d members, want 2", len(found.Members))
	}
	if len(res.Unresolved) != 0 {
		t.Fatalf("%d still unresolved, want 0 (the pair was auto-accepted)", len(res.Unresolved))
	}
}

// TestLevel4ToggleLeavesPhase1BitIdentical is the M11 exit gate's headline
// property: toggling level 4 changes nothing about what levels 1-3 decided.
// It is checked here over real, adversarial seed data via the exported Run
// function directly — no database needed, matching this package's existing
// no-dependency pure tests.
func TestLevel4ToggleLeavesPhase1BitIdentical(t *testing.T) {
	events := twoUnresolvedCandidates(t)
	// Add a genuine L1 pair (shared business_event_id) so there is real
	// Phase 1 output to compare, not just the level-4 candidates.
	events = append(events,
		canonical.Event{
			CanonicalID: "cccccccccccccccccccc", SourceRecordID: 3, BusinessEventID: "be0001",
			Partner: "P002", Source: "originator", EventType: "disbursement",
			BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 9, 0, 0, 0, time.UTC),
			Amount: mustAmount(t, "50000.00"), Currency: "INR",
			SourceStatus: "COMPLETED", CanonicalStatus: "SUCCESS",
			RawLocation: "test:3", PayloadHash: "h3", BatchKey: "b2",
		},
		canonical.Event{
			CanonicalID: "dddddddddddddddddddd", SourceRecordID: 4, BusinessEventID: "be0001",
			Partner: "P002", Source: "bank", EventType: "disbursement",
			BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 9, 30, 0, 0, time.UTC),
			Amount: mustAmount(t, "50000.00"), Currency: "INR",
			SourceStatus: "SETTLED", CanonicalStatus: "SUCCESS",
			RawLocation: "test:4", PayloadHash: "h4", BatchKey: "b2",
		},
	)

	off := testRulesForDB()
	on := testLevel4Rules(t, true, 0.5, 0.3)

	resOff, err := Run(cloneEvents(events), off, farClock)
	if err != nil {
		t.Fatal(err)
	}
	resOn, err := Run(cloneEvents(events), on, farClock)
	if err != nil {
		t.Fatal(err)
	}

	phase1Only := func(groups []Group) []Group {
		var out []Group
		for _, g := range groups {
			if g.Level != LevelProbable {
				out = append(out, g)
			}
		}
		return out
	}
	offGroups, onGroups := phase1Only(resOff.Groups), phase1Only(resOn.Groups)
	if len(offGroups) != len(onGroups) {
		t.Fatalf("Phase 1 group count differs: off=%d on=%d", len(offGroups), len(onGroups))
	}
	for i := range offGroups {
		if offGroups[i].GroupID != onGroups[i].GroupID {
			t.Errorf("Phase 1 group %d differs: off=%s on=%s", i, offGroups[i].GroupID, onGroups[i].GroupID)
		}
	}
	if len(resOff.Pending) != len(resOn.Pending) {
		t.Errorf("Pending count differs: off=%d on=%d", len(resOff.Pending), len(resOn.Pending))
	}
	// The L1 pair (be0001) must have matched identically in both runs,
	// regardless of level 4 being on.
	be0001Matched := func(res Result) bool {
		for _, g := range res.Groups {
			if g.BusinessEventID == "be0001" {
				return true
			}
		}
		return false
	}
	if be0001Matched(resOff) != be0001Matched(resOn) {
		t.Fatal("the genuine L1 pair's outcome differs between level4 off and on")
	}
}

func cloneEvents(events []canonical.Event) []canonical.Event {
	out := make([]canonical.Event, len(events))
	copy(out, events)
	return out
}

// TestLevel4PartitionBoundIsARulesetValue is the post-freeze regression
// test for what the Seed C cold run found: the per-partition candidate
// bound was a code constant of 60 and every real partition exceeded it, so
// level 4 never ran. The bound now comes from
// matching.level4.max_partition_candidates; omitted means the default (200).
// A partition over the bound is skipped and reported, never searched
// partially; one under it is searched.
func TestLevel4PartitionBoundIsARulesetValue(t *testing.T) {
	events := twoUnresolvedCandidates(t)

	// Bound of 1: the two-candidate partition is over it → skipped, reported.
	rules := testLevel4Rules(t, true, 0.5, 0.3)
	rules.Matching.Level4.MaxPartitionCandidates = 1
	res, err := Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SkippedPartitions) != 1 || len(res.Proposals) != 0 {
		t.Fatalf("bound 1 should skip the partition and report it: skipped=%v proposals=%d", res.SkippedPartitions, len(res.Proposals))
	}
	for _, g := range res.Groups {
		if g.Level == LevelProbable {
			t.Fatalf("a skipped partition must not produce an L4 group")
		}
	}
	if len(res.Unresolved) != 2 {
		t.Fatalf("a skipped partition leaves its events unresolved, got %d", len(res.Unresolved))
	}

	// Omitted (zero): the default applies and the partition is searched.
	rules.Matching.Level4.MaxPartitionCandidates = 0
	if got := level4MaxPartitionSize(rules.Matching.Level4); got != ruleset.DefaultLevel4MaxPartitionCandidates {
		t.Fatalf("zero must mean the default %d, got %d", ruleset.DefaultLevel4MaxPartitionCandidates, got)
	}
	res, err = Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SkippedPartitions) != 0 {
		t.Fatalf("under the default bound nothing should be skipped: %v", res.SkippedPartitions)
	}
	found := false
	for _, g := range res.Groups {
		if g.Level == LevelProbable {
			found = true
		}
	}
	if !found {
		t.Fatalf("under the default bound the pair should have been searched and accepted")
	}
}

// TestLevel4NeverAutoAcceptsUnequalAmounts is the post-freeze policy gate:
// a pair whose amounts differ may be proposed, never auto-accepted, no
// matter how high it scores. The Seed C re-run showed why — 54
// amount-mismatch pairs auto-reconciled at 0.85, because a ₹10 delta on
// ₹1 lakh is invisible to a [0,1]-scaled amount feature.
func TestLevel4NeverAutoAcceptsUnequalAmounts(t *testing.T) {
	events := twoUnresolvedCandidates(t)
	events[1].Amount = mustAmount(t, "99990.00") // ₹10 short of the instruction
	rules := testLevel4Rules(t, true, 0.5, 0.3)
	rules.Matching.Level4.Weights["amount_delta_scaled"] = 0 // make the model blind to it, as the trained one effectively is

	res, err := Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range res.Groups {
		if g.Level == LevelProbable {
			t.Fatalf("unequal amounts must never be auto-accepted: %+v", g)
		}
	}
	if len(res.Proposals) != 1 {
		t.Fatalf("expected exactly one proposal for the approver, got %d", len(res.Proposals))
	}
	if len(res.Unresolved) != 2 {
		t.Fatalf("a proposed pair stays unresolved until confirmed, got %d unresolved", len(res.Unresolved))
	}
	found := false
	for _, tr := range res.Trace {
		if tr.Level == LevelProbable && tr.Decision == DecisionProposed && tr.Evidence["amounts_equal"] == false {
			found = true
		}
	}
	if !found {
		t.Fatalf("the trace must say the amounts differ; got %+v", res.Trace)
	}

	// Equal amounts, same model: auto-accepted, as before.
	events[1].Amount = events[0].Amount
	res, err = Run(events, rules, farClock)
	if err != nil {
		t.Fatal(err)
	}
	accepted := false
	for _, g := range res.Groups {
		if g.Level == LevelProbable {
			accepted = true
		}
	}
	if !accepted {
		t.Fatalf("with equal amounts the same pair should auto-accept")
	}
}
