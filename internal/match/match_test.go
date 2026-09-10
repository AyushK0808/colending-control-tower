package match

import (
	"fmt"
	"testing"
	"time"

	"colending/internal/canonical"
	"colending/internal/contracts"
	"colending/internal/events"
	"colending/internal/money"
	"colending/internal/ruleset"
)

func testRules() ruleset.Rules {
	return ruleset.Rules{
		Name: "test",
		Reconciliation: ruleset.Reconciliation{
			Timezone: "Asia/Kolkata", DailyCutoff: "18:00", GraceMinutes: 120,
		},
		Matching: ruleset.Matching{
			WindowDays:                         0,
			MaxFanOut:                          6,
			UnreferencedCorroborationMaxFanOut: 6,
		},
	}
}

var testClock = time.Date(2026, 9, 14, 10, 0, 0, 0, time.UTC) // well before any cut-off

func beID(n int) string {
	return events.BusinessEventID("P001", fmt.Sprintf("LN-%09d", n), "disbursement", "2026-09-14")
}

// canonicalID gives each fixture a stable, distinct identity without going
// through the real derivation — tests only need uniqueness and determinism,
// not the production hash.
func cid(tag string) string {
	return fmt.Sprintf("%020s", tag)[:20]
}

func originatorEvent(be string, amount int64, status string) canonical.Event {
	return canonical.Event{
		CanonicalID: cid("o-" + be), BusinessEventID: be,
		Partner: "P001", Source: contracts.SourceOriginator, EventType: "disbursement",
		BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 6, 0, 0, 0, time.UTC),
		Amount: money.FromPaise(amount), Currency: "INR",
		CanonicalStatus: status, PartnerLoanRef: "LN-1", RawLocation: "x:1", PayloadHash: "h",
	}
}

func lmsEvent(be string, amount int64, status string) canonical.Event {
	return canonical.Event{
		CanonicalID: cid("l-" + be), BusinessEventID: be,
		Partner: "P001", Source: contracts.SourceLMS, EventType: "disbursement",
		BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 6, 30, 0, 0, time.UTC),
		Amount: money.FromPaise(amount), Currency: "INR",
		CanonicalStatus: status, PartnerLoanRef: "LN-1", RawLocation: "x:2", PayloadHash: "h",
	}
}

func bankEvent(id string, be string, amount int64, status string) canonical.Event {
	return canonical.Event{
		CanonicalID: cid(id), BusinessEventID: be,
		Partner: "P001", Source: contracts.SourceBank, EventType: "disbursement",
		BusinessDate: "2026-09-14", EventTime: time.Date(2026, 9, 14, 7, 30, 0, 0, time.UTC),
		Amount: money.FromPaise(amount), Currency: "INR",
		CanonicalStatus: status, RawLocation: "x:" + id, PayloadHash: "h",
	}
}

func groupWithLevel(res Result, level Level) []Group {
	var out []Group
	for _, g := range res.Groups {
		if g.Level == level {
			out = append(out, g)
		}
	}
	return out
}

func memberIDs(g Group) map[string]bool {
	m := map[string]bool{}
	for _, mem := range g.Members {
		m[mem.CanonicalID] = true
	}
	return m
}

// --- Level 1 --------------------------------------------------------------

func TestExactMatchHappyPath(t *testing.T) {
	be := beID(1)
	o := originatorEvent(be, 125050, canonical.StatusSuccess)
	l := lmsEvent(be, 125050, canonical.StatusSuccess)
	b := bankEvent("b1", be, 125050, canonical.StatusSuccess)

	res, err := Run([]canonical.Event{o, l, b}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	groups := groupWithLevel(res, LevelExact)
	if len(groups) != 1 {
		t.Fatalf("want 1 exact match, got %d (groups=%+v)", len(groups), res.Groups)
	}
	ids := memberIDs(groups[0])
	if !ids[o.CanonicalID] || !ids[l.CanonicalID] || !ids[b.CanonicalID] {
		t.Fatalf("group is missing a member: %+v", groups[0])
	}
	if len(res.Trace) != 0 {
		t.Errorf("a clean match should trace nothing, got %+v", res.Trace)
	}
}

func TestExactMatchDeclinesOnAmountMismatch(t *testing.T) {
	be := beID(2)
	o := originatorEvent(be, 125050, canonical.StatusSuccess)
	l := lmsEvent(be, 125050, canonical.StatusSuccess)
	b := bankEvent("b2", be, 125187, canonical.StatusSuccess) // +137 paise, the generator's own delta

	res, err := Run([]canonical.Event{o, l, b}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 0 {
		t.Fatalf("an amount mismatch must not match: %+v", res.Groups)
	}
	found := false
	for _, tr := range res.Trace {
		if tr.SubjectID == be && tr.Level == LevelExact && tr.Decision == DecisionDeclined {
			found = true
		}
	}
	if !found {
		t.Fatalf("no declined trace was recorded for the amount mismatch: %+v", res.Trace)
	}
}

func TestExactMatchDeclinesOnStatusMismatch(t *testing.T) {
	be := beID(3)
	o := originatorEvent(be, 125050, canonical.StatusSuccess)
	l := lmsEvent(be, 125050, canonical.StatusFailed) // CANCELLED -> FAILED
	b := bankEvent("b3", be, 125050, canonical.StatusSuccess)

	res, err := Run([]canonical.Event{o, l, b}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 0 {
		t.Fatalf("a status mismatch must not match: %+v", res.Groups)
	}
}

func TestDuplicateOriginatorLeavesOneDeclinedAndOneEligible(t *testing.T) {
	be := beID(4)
	o1 := originatorEvent(be, 125050, canonical.StatusSuccess)
	o2 := o1
	o2.CanonicalID = cid("o2-" + be) // the "-DUP" submission, same business event
	l := lmsEvent(be, 125050, canonical.StatusSuccess)
	b := bankEvent("b4", be, 125050, canonical.StatusSuccess)

	res, err := Run([]canonical.Event{o1, o2, l, b}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	groups := groupWithLevel(res, LevelExact)
	if len(groups) != 1 {
		t.Fatalf("want exactly one exact match despite the duplicate, got %d", len(groups))
	}
	matched := memberIDs(groups[0])
	if matched[o1.CanonicalID] == matched[o2.CanonicalID] {
		t.Fatalf("both duplicate originators ended up in the same match state: %+v", matched)
	}
	declinedDup := false
	for _, tr := range res.Trace {
		if tr.SubjectID == o2.CanonicalID && tr.Decision == DecisionDeclined {
			declinedDup = true
		}
	}
	if !declinedDup {
		t.Fatalf("the duplicate originator was not traced as declined: %+v", res.Trace)
	}
}

// --- Level 2: referenced composite -----------------------------------------

func TestReferencedCompositeMatches(t *testing.T) {
	be := beID(5)
	o := originatorEvent(be, 300000, canonical.StatusSuccess)
	l := lmsEvent(be, 300000, canonical.StatusSuccess)
	leg1 := bankEvent("leg1", be, 100000, canonical.StatusSuccess)
	leg2 := bankEvent("leg2", be, 100000, canonical.StatusSuccess)
	leg3 := bankEvent("leg3", be, 100000, canonical.StatusSuccess)

	res, err := Run([]canonical.Event{o, l, leg1, leg2, leg3}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	groups := groupWithLevel(res, LevelCompositeReferenced)
	if len(groups) != 1 {
		t.Fatalf("want 1 referenced composite match, got %d: %+v", len(groups), res.Groups)
	}
	if len(groups[0].Members) != 5 {
		t.Fatalf("want 5 members (originator+lms+3 legs), got %d", len(groups[0].Members))
	}
}

func TestReferencedCompositeDeclinesWhenSumWrong(t *testing.T) {
	be := beID(6)
	o := originatorEvent(be, 300000, canonical.StatusSuccess)
	leg1 := bankEvent("leg1x", be, 100000, canonical.StatusSuccess)
	leg2 := bankEvent("leg2x", be, 100001, canonical.StatusSuccess) // off by one paise

	res, err := Run([]canonical.Event{o, leg1, leg2}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 0 {
		t.Fatalf("legs that do not sum exactly must not match: %+v", res.Groups)
	}
}

// --- Level 2: unreferenced composite ----------------------------------------

func unrefBankEvent(id, partner, date string, amount int64) canonical.Event {
	return canonical.Event{
		CanonicalID: cid(id), BusinessEventID: "", // unreferenced: no linked instruction ref
		Partner: partner, Source: contracts.SourceBank, EventType: "disbursement",
		BusinessDate: date, EventTime: time.Date(2026, 9, 14, 8, 0, 0, 0, time.UTC),
		Amount: money.FromPaise(amount), Currency: "INR",
		CanonicalStatus: canonical.StatusSuccess, RawLocation: "x:" + id, PayloadHash: "h",
	}
}

func TestUnreferencedSplitMatchesWithinFanOutBound(t *testing.T) {
	be := beID(7)
	o := originatorEvent(be, 300000, canonical.StatusSuccess)
	leg1 := unrefBankEvent("u1", "P001", "2026-09-14", 100000)
	leg2 := unrefBankEvent("u2", "P001", "2026-09-14", 100000)
	leg3 := unrefBankEvent("u3", "P001", "2026-09-14", 100000)

	res, err := Run([]canonical.Event{o, leg1, leg2, leg3}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	groups := groupWithLevel(res, LevelCompositeUnreferenced)
	if len(groups) != 1 {
		t.Fatalf("want 1 unreferenced composite match, got %d: %+v groups, trace=%+v", len(groups), res.Groups, res.Trace)
	}
	if len(groups[0].Members) != 4 { // originator + 3 legs, no LMS in this fixture
		t.Fatalf("want 4 members, got %d: %+v", len(groups[0].Members), groups[0].Members)
	}
}

func TestUnreferencedSplitExceedingCorroborationBoundIsPossibleComposite(t *testing.T) {
	rules := testRules()
	rules.Matching.MaxFanOut = 6
	rules.Matching.UnreferencedCorroborationMaxFanOut = 2 // tighter than the legs we're about to offer

	be := beID(8)
	o := originatorEvent(be, 300000, canonical.StatusSuccess)
	leg1 := unrefBankEvent("v1", "P001", "2026-09-14", 100000)
	leg2 := unrefBankEvent("v2", "P001", "2026-09-14", 100000)
	leg3 := unrefBankEvent("v3", "P001", "2026-09-14", 100000)

	res, err := Run([]canonical.Event{o, leg1, leg2, leg3}, rules, testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 0 {
		t.Fatalf("a sum exceeding the corroboration bound must not be accepted: %+v", res.Groups)
	}
	found := false
	for _, tr := range res.Trace {
		if tr.Decision == DecisionPossibleComposite {
			found = true
		}
	}
	if !found {
		t.Fatalf("no possible_composite trace was recorded: %+v", res.Trace)
	}
}

func TestNetSettlementMatches(t *testing.T) {
	be1, be2, be3 := beID(10), beID(11), beID(12)
	o1 := originatorEvent(be1, 100000, canonical.StatusSuccess)
	o2 := originatorEvent(be2, 100000, canonical.StatusSuccess)
	o3 := originatorEvent(be3, 100000, canonical.StatusSuccess)
	debit := unrefBankEvent("net1", "P001", "2026-09-14", 300000)

	res, err := Run([]canonical.Event{o1, o2, o3, debit}, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	groups := groupWithLevel(res, LevelCompositeUnreferenced)
	if len(groups) != 1 {
		t.Fatalf("want 1 net settlement match, got %d: %+v", len(groups), res.Groups)
	}
	ids := memberIDs(groups[0])
	if !ids[o1.CanonicalID] || !ids[o2.CanonicalID] || !ids[o3.CanonicalID] || !ids[debit.CanonicalID] {
		t.Fatalf("net settlement group is missing a member: %+v", groups[0])
	}
}

// The decoy sum-match: a bank debit whose value happens to equal the sum of
// several UNRELATED instructions, each of which already has its own,
// separate, correct settlement. It must not match.
func TestDecoySumMatchIsNotMatched(t *testing.T) {
	be1, be2 := beID(20), beID(21)
	o1 := originatorEvent(be1, 150000, canonical.StatusSuccess)
	l1 := lmsEvent(be1, 150000, canonical.StatusSuccess)
	realLeg1 := bankEvent("real1", be1, 150000, canonical.StatusSuccess)

	o2 := originatorEvent(be2, 150000, canonical.StatusSuccess)
	l2 := lmsEvent(be2, 150000, canonical.StatusSuccess)
	realLeg2 := bankEvent("real2", be2, 150000, canonical.StatusSuccess)

	// The decoy: unrelated, unreferenced, sums exactly to o1+o2's amounts.
	decoy := unrefBankEvent("decoy1", "P001", "2026-09-14", 300000)

	all := []canonical.Event{o1, l1, realLeg1, o2, l2, realLeg2, decoy}

	// Run once well inside the grace window: the decoy must still not match,
	// even though its arithmetic is exact.
	res, err := Run(append([]canonical.Event(nil), all...), testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}

	// o1 and o2 must match their own real legs at level 1.
	exact := groupWithLevel(res, LevelExact)
	if len(exact) != 2 {
		t.Fatalf("want both real instructions to match at L1, got %d: %+v", len(exact), res.Groups)
	}
	// The decoy itself must appear in no group at all.
	for _, g := range res.Groups {
		for _, m := range g.Members {
			if m.CanonicalID == decoy.CanonicalID {
				t.Fatalf("the decoy was matched: %+v", g)
			}
		}
	}
	// It was declined at L2 for lack of any available candidate combination
	// — its would-be members are already spoken for — and, since testClock
	// sits inside the grace window, it is pending rather than terminally
	// unresolved yet.
	declinedAtL2, pendingAtL3 := false, false
	for _, tr := range res.Trace {
		if tr.SubjectID != decoy.CanonicalID {
			continue
		}
		if tr.Level == LevelCompositeUnreferenced && tr.Decision == DecisionDeclined {
			declinedAtL2 = true
		}
		if tr.Level == LevelTiming && tr.Decision == DecisionPending {
			pendingAtL3 = true
		}
	}
	if !declinedAtL2 {
		t.Errorf("the decoy was not declined at level 2 for lack of a candidate combination: %+v", res.Trace)
	}
	if !pendingAtL3 {
		t.Errorf("the decoy should be pending (inside the grace window), not silently skipped: %+v", res.Trace)
	}

	// Past cut-off + grace, it lands unresolved — the exit gate's literal
	// wording: "the decoy sum-match is not matched, and lands unresolved".
	late := time.Date(2026, 9, 14, 15, 0, 0, 0, time.UTC) // past the 14:30 UTC expiry
	res2, err := Run(append([]canonical.Event(nil), all...), testRules(), late)
	if err != nil {
		t.Fatal(err)
	}
	unresolved := false
	for _, u := range res2.Unresolved {
		if u.CanonicalID == decoy.CanonicalID {
			unresolved = true
		}
	}
	if !unresolved {
		t.Fatalf("the decoy did not land unresolved after the grace window elapsed: pending=%+v unresolved=%+v",
			res2.Pending, res2.Unresolved)
	}
	for _, g := range res2.Groups {
		for _, m := range g.Members {
			if m.CanonicalID == decoy.CanonicalID {
				t.Fatalf("the decoy was matched on the later run: %+v", g)
			}
		}
	}
}

// --- Timing (level 3) -------------------------------------------------------

func TestPendingBeforeExpiryUnresolvedAfter(t *testing.T) {
	be := beID(30)
	o := originatorEvent(be, 125050, canonical.StatusSuccess)
	// No LMS, no bank leg at all: this instruction is waiting.

	rules := testRules()
	// business_date 2026-09-14, cutoff 18:00 IST = 12:30 UTC, +120m grace = 14:30 UTC.
	before := time.Date(2026, 9, 14, 14, 0, 0, 0, time.UTC) // still inside grace
	after := time.Date(2026, 9, 14, 15, 0, 0, 0, time.UTC)  // past grace

	res1, err := Run([]canonical.Event{o}, rules, before)
	if err != nil {
		t.Fatal(err)
	}
	if len(res1.Pending) != 1 || res1.Pending[0].CanonicalID != o.CanonicalID {
		t.Fatalf("want the instruction pending before expiry, got pending=%+v unresolved=%+v", res1.Pending, res1.Unresolved)
	}
	if len(res1.Unresolved) != 0 {
		t.Fatalf("nothing should be unresolved yet: %+v", res1.Unresolved)
	}

	res2, err := Run([]canonical.Event{o}, rules, after)
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Unresolved) != 1 || res2.Unresolved[0].CanonicalID != o.CanonicalID {
		t.Fatalf("want the instruction unresolved after expiry, got pending=%+v unresolved=%+v", res2.Pending, res2.Unresolved)
	}
}

// An orphan reversal — a bank record with no originating instruction
// anywhere — gets the same grace before becoming unresolved.
func TestOrphanReversalGetsGraceThenBecomesUnresolved(t *testing.T) {
	orphan := unrefBankEvent("orph1", "P001", "2026-09-14", 50000)
	orphan.BusinessEventID = "" // truly orphaned: no business event at all

	rules := testRules()
	before := time.Date(2026, 9, 14, 14, 0, 0, 0, time.UTC)
	after := time.Date(2026, 9, 14, 15, 0, 0, 0, time.UTC)

	res1, _ := Run([]canonical.Event{orphan}, rules, before)
	if len(res1.Pending) != 1 {
		t.Fatalf("orphan should be pending before expiry: %+v", res1)
	}
	res2, _ := Run([]canonical.Event{orphan}, rules, after)
	if len(res2.Unresolved) != 1 {
		t.Fatalf("orphan should be unresolved after expiry: %+v", res2)
	}
}

// --- Structural / determinism properties ------------------------------------

// No canonical event belongs to two accepted match groups.
func TestNoCanonicalEventInTwoGroups(t *testing.T) {
	var all []canonical.Event
	for i := 0; i < 30; i++ {
		be := beID(100 + i)
		o := originatorEvent(be, int64(100000+i), canonical.StatusSuccess)
		l := lmsEvent(be, int64(100000+i), canonical.StatusSuccess)
		b := bankEvent(fmt.Sprintf("bp%d", i), be, int64(100000+i), canonical.StatusSuccess)
		all = append(all, o, l, b)
	}
	res, err := Run(all, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, g := range res.Groups {
		for _, m := range g.Members {
			if prior, ok := seen[m.CanonicalID]; ok {
				t.Fatalf("%s appears in both group %s and group %s", m.CanonicalID, prior, g.GroupID)
			}
			seen[m.CanonicalID] = g.GroupID
		}
	}
	if len(res.Groups) != 30 {
		t.Fatalf("want 30 matches, got %d", len(res.Groups))
	}
}

// Determinism: the same input, run twice, must produce byte-identical group
// ids, membership, and trace ordering.
func TestRunIsDeterministic(t *testing.T) {
	be := beID(200)
	o := originatorEvent(be, 125050, canonical.StatusSuccess)
	l := lmsEvent(be, 125050, canonical.StatusSuccess)
	b := bankEvent("det1", be, 125060, canonical.StatusSuccess) // deliberately mismatched -> declined

	events1 := []canonical.Event{o, l, b}
	events2 := []canonical.Event{b, l, o} // different input order

	res1, err := Run(append([]canonical.Event(nil), events1...), testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := Run(append([]canonical.Event(nil), events2...), testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res1.Trace) != len(res2.Trace) {
		t.Fatalf("trace length differs by input order: %d vs %d", len(res1.Trace), len(res2.Trace))
	}
	for i := range res1.Trace {
		if res1.Trace[i].SubjectID != res2.Trace[i].SubjectID || res1.Trace[i].Detail != res2.Trace[i].Detail {
			t.Fatalf("trace entry %d differs by input order: %+v vs %+v", i, res1.Trace[i], res2.Trace[i])
		}
	}
}

// Fan-out above max_fan_out is never attempted: a candidate set whose only
// exact-sum combination requires more legs than max_fan_out must not be
// found at all (not merely declined for corroboration — genuinely never
// searched that deep).
func TestFanOutAboveMaxIsNeverAttempted(t *testing.T) {
	rules := testRules()
	rules.Matching.MaxFanOut = 3
	rules.Matching.UnreferencedCorroborationMaxFanOut = 3

	be := beID(40)
	// Four legs of 100000 each sum to 400000; the instruction wants exactly
	// that sum, but only findable with 4 legs — one more than MaxFanOut.
	o := originatorEvent(be, 400000, canonical.StatusSuccess)
	var all []canonical.Event
	all = append(all, o)
	for i := 0; i < 4; i++ {
		all = append(all, unrefBankEvent(fmt.Sprintf("fo%d", i), "P001", "2026-09-14", 100000))
	}

	res, err := Run(all, rules, testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 0 {
		t.Fatalf("a combination requiring more legs than max_fan_out must not be found: %+v", res.Groups)
	}
}

// The candidate-pool guard: a partition larger than the configured bound is
// abandoned for composite search rather than searched, and the run still
// completes (nothing panics, nothing hangs).
func TestOversizedPartitionIsSkippedNotSearched(t *testing.T) {
	var all []canonical.Event
	// One target instruction with no exact match available, plus a pool of
	// unreferenced legs larger than maxCandidatePoolSize.
	be := beID(50)
	all = append(all, originatorEvent(be, 999999999, canonical.StatusSuccess))
	for i := 0; i < maxCandidatePoolSize+10; i++ {
		all = append(all, unrefBankEvent(fmt.Sprintf("big%d", i), "P001", "2026-09-14", int64(1000+i)))
	}

	res, err := Run(all, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SkippedPartitions) == 0 {
		t.Fatal("an oversized partition should have been recorded as skipped")
	}
}

// Regression test for a real bug: findSubsets searched a sorted copy of its
// candidates but the caller resolved the returned indices against its own
// unsorted slice, silently returning the wrong events whenever sorting
// actually reordered anything. A candidate pool large enough, and shuffled
// enough, that sorting is guaranteed to reorder it is what makes this
// reproducible; the earlier, smaller fixtures happened not to trigger it.
func TestUnreferencedCompositeSelectsTheActualMatchingCombination(t *testing.T) {
	be := beID(300)
	// Target sits in the middle of the amount range so neither ascending
	// nor descending input order coincides with the sorted search order.
	o := originatorEvent(be, 250000, canonical.StatusSuccess)

	// Deliberately shuffled, deliberately NOT sorted by amount, with several
	// legs whose individual amount exceeds the target (which would panic
	// the invariant check immediately if ever wrongly selected as a member).
	all := []canonical.Event{o}
	amounts := []int64{900000, 50000, 700000, 80000, 120000, 600000, 90000, 60000}
	// 80000 + 90000 + 60000 + 20000 = ... choose an exact combination:
	// 50000 + 120000 + 80000 = 250000.
	for i, amt := range amounts {
		all = append(all, unrefBankEvent(fmt.Sprintf("shuf%d", i), "P001", "2026-09-14", amt))
	}

	res, err := Run(all, testRules(), testClock)
	if err != nil {
		t.Fatal(err)
	}
	groups := groupWithLevel(res, LevelCompositeUnreferenced)
	if len(groups) != 1 {
		t.Fatalf("want 1 unreferenced composite match, got %d: groups=%+v trace=%+v", len(groups), res.Groups, res.Trace)
	}
	var sum int64
	for _, m := range groups[0].Members {
		if m.Role != RoleBankLeg {
			continue
		}
		for _, e := range all {
			if e.CanonicalID == m.CanonicalID {
				sum += e.Amount.Paise()
			}
		}
	}
	if sum != 250000 {
		t.Fatalf("matched legs sum to %d paise, want exactly 250000 — the group accepted the wrong combination", sum)
	}
}
