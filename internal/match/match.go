// Package match implements the deterministic matching levels: exact,
// composite, timing, and the unresolved fallback — brief §6 levels 1, 2, 3
// and 5. Level 4 (probable/fuzzy matching) is Phase 2 stretch work and lives
// outside this package.
//
// Everything here is a pure function of its inputs: a slice of canonical
// events, the active ruleset, and the simulated clock's current instant. No
// database, no goroutines, no map iteration that a caller could observe —
// every candidate set this package builds is sorted before it is searched, so
// the same input always produces the same output, byte for byte. That purity
// is not a style preference: brief §8 demands "same inputs, configuration,
// seed, and rule version produce the same result", and `ctl verify full`
// proves it by calling this package twice — once against the live database's
// history, once from a fresh recompute — and asserting the hashes agree.
//
// # Why arithmetic alone is never enough
//
// Level 2 accepts a composite candidate only when the sum is corroborated:
// every leg carries the instruction reference (a referenced split — the
// strongest possible signal, checked with no search at all), or the fan-out
// is bounded and the legs share no other explanation (an unreferenced split
// or a net settlement). A sum that is arithmetically exact but uncorroborated
// is never accepted; it surfaces unresolved with a POSSIBLE_COMPOSITE hint.
// The generator's decoy sum-matches exist to prove this distinction is real:
// an unrelated bank debit whose value happens to equal the sum of several
// unrelated instructions must never be matched, and it is not — not because
// its arithmetic is rejected, but because its member instructions are, by
// construction, already matched elsewhere and are therefore never candidates
// at all by the time the composite search runs.
package match

import (
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"sort"
	"strings"
	"time"

	"colending/internal/canonical"
	"colending/internal/contracts"
	"colending/internal/money"
	"colending/internal/ruleset"
)

// Level names a matching level. Values are stored verbatim in match_group and
// match_trace, so they are part of the schema, not a display label.
type Level string

const (
	LevelExact                 Level = "L1_EXACT"
	LevelCompositeReferenced   Level = "L2_COMPOSITE_REFERENCED"
	LevelCompositeUnreferenced Level = "L2_COMPOSITE_UNREFERENCED"
	LevelTiming                Level = "L3_TIMING"
	LevelUnresolved            Level = "L5_UNRESOLVED"
)

// Role names a member's part in an accepted match group.
type Role string

const (
	RoleOriginator Role = "originator"
	RoleLMS        Role = "lms"
	RoleBankLeg    Role = "bank_leg"
)

// Decision names the outcome recorded in a trace entry.
type Decision string

const (
	DecisionDeclined          Decision = "declined"
	DecisionPending           Decision = "pending"
	DecisionPossibleComposite Decision = "possible_composite"
	DecisionUnresolved        Decision = "unresolved"
)

// SubjectType distinguishes a trace entry keyed by business event from one
// keyed by an individual canonical event — an unreferenced bank leg has no
// business event of its own to be traced under.
type SubjectType string

const (
	SubjectBusinessEvent  SubjectType = "business_event"
	SubjectCanonicalEvent SubjectType = "canonical_event"
)

// FindingPossibleComposite is raised alongside a possible_composite trace
// entry so the exception queue (M6) can surface it without re-deriving it
// from match_trace.
const FindingPossibleComposite = "POSSIBLE_COMPOSITE"

// Member is one canonical event's part in an accepted Group.
type Member struct {
	CanonicalID string
	Role        Role
}

// Group is one accepted match: the unit `one_accepted_match_per_event`
// protects. GroupID is derived from Level and the sorted member canonical
// ids, never allocated, so recomputing the same match from zero produces the
// same id.
type Group struct {
	GroupID         string
	Level           Level
	BusinessEventID string // empty for a composite that spans none uniquely, e.g. net settlement over several
	Members         []Member
	Evidence        map[string]any
}

// TraceEntry is one level's evaluation of a subject that did not (yet) match.
type TraceEntry struct {
	SubjectType SubjectType
	SubjectID   string
	Level       Level
	Decision    Decision
	Detail      string
	Evidence    map[string]any
}

// PendingState is a canonical event this run wants moved to (or kept in)
// 'pending', with the instant it stops being merely absent.
type PendingState struct {
	CanonicalID string
	ExpiresAt   time.Time
}

// UnresolvedState is a canonical event this run wants moved to 'unresolved'
// — either freshly declined, or a pending item whose grace window has
// elapsed against now.
type UnresolvedState struct {
	CanonicalID string
}

// Result is everything one matching pass decided.
type Result struct {
	Groups     []Group
	Pending    []PendingState
	Unresolved []UnresolvedState
	Trace      []TraceEntry
	// SkippedPartitions names (partner, business_date) partitions whose
	// composite candidate pool exceeded the configured bound and were
	// searched for corroborated pairs only up to that bound — never allowed
	// to grow unboundedly. Populated only when the guard actually triggers,
	// so an empty slice here is the expected case on real data.
	SkippedPartitions []string
	// Proposals is brief §6 level 4's match_proposal output: scored pairs in
	// [propose_threshold, accept_threshold) that require an approver's
	// explicit confirmation. Always empty when matching.level4.enabled is
	// false.
	Proposals []Proposal
}

// maxCandidatePoolSize bounds how many unmatched instructions plus
// unreferenced bank legs a single (partner, business_date) partition may
// contribute to composite search before the search is abandoned for that
// partition. It exists purely as a circuit breaker: partition first, bound
// second, so a misconfigured population cannot make the search quadratic. Real
// partitions in this build hold a few dozen candidates at most.
const maxCandidatePoolSize = 500

// Run evaluates every event in events against levels 1, 2 and 3, in that
// order, and returns what changed.
//
// events must be exactly the canonical events not yet in recon_state
// 'matched' — the caller excludes matched events at the query, not here,
// because re-including them would let a coincidental amount match against an
// already-settled event corrupt a search that has no business considering it.
// A previously 'pending' event MAY be included: if its counterpart has since
// been canonicalised, it is eligible to match at L1/L2 on this run exactly
// like a fresh 'unresolved' one.
func Run(events []canonical.Event, rules ruleset.Rules, now time.Time) (Result, error) {
	loc, err := rules.Reconciliation.Location()
	if err != nil {
		return Result{}, err
	}
	cutoffMinute, err := rules.Reconciliation.CutoffMinute()
	if err != nil {
		return Result{}, err
	}

	byID := make(map[string]canonical.Event, len(events))
	for _, e := range events {
		byID[e.CanonicalID] = e
	}

	r := &runner{
		rules:   rules,
		now:     now,
		loc:     loc,
		cutoff:  cutoffMinute,
		grace:   time.Duration(rules.Reconciliation.GraceMinutes) * time.Minute,
		matched: map[string]bool{},
		byID:    byID,
	}

	sortEvents(events)
	byBusinessEvent, noBusinessEvent := partitionByBusinessEvent(events)

	// Level 1 and the referenced flavour of level 2 both operate within one
	// business event's own group of records — the strongest possible
	// identity signal — so they run together, business event by business
	// event, in a fixed order over sorted keys.
	keys := make([]string, 0, len(byBusinessEvent))
	for k := range byBusinessEvent {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, beID := range keys {
		r.matchBusinessEvent(beID, byBusinessEvent[beID])
	}

	// Level 2's unreferenced flavour — splits and net settlements with no
	// leg carrying an instruction reference — searches within (partner,
	// business_date) partitions over whatever level 1 left unmatched.
	r.matchUnreferencedComposites(events, noBusinessEvent)

	// Level 3: anything still unmatched is evaluated against the clock.
	r.evaluateTiming(events)

	// Level 4: brief §6's probable matching, over exactly what levels 1-3
	// left unresolved. A no-op unless matching.level4.enabled is true — see
	// level4.go's package doc for why that makes "toggling it off leaves
	// every Phase 1 number bit-identical" a structural property, not a claim.
	r.runLevel4()

	return r.result, nil
}

type runner struct {
	rules  ruleset.Rules
	now    time.Time
	loc    *time.Location
	cutoff int
	grace  time.Duration

	matched map[string]bool // canonical_id -> consumed by a group this run
	// compositeEligible marks a business_event_id whose group had zero bank
	// legs, so its originator instruction may be searched by the
	// unreferenced composite pass. See markCompositeEligible.
	compositeEligible map[string]bool
	// byID resolves a canonical_id back to its full event, for level 4's
	// pairwise re-examination of whatever levels 1-3 left unresolved.
	byID   map[string]canonical.Event
	result Result
}

func partitionByBusinessEvent(events []canonical.Event) (map[string][]canonical.Event, []canonical.Event) {
	byID := map[string][]canonical.Event{}
	var without []canonical.Event
	for _, e := range events {
		if e.BusinessEventID == "" {
			without = append(without, e)
			continue
		}
		byID[e.BusinessEventID] = append(byID[e.BusinessEventID], e)
	}
	return byID, without
}

// matchBusinessEvent attempts L1 exact and L2 referenced-composite for one
// business event's own records.
func (r *runner) matchBusinessEvent(beID string, group []canonical.Event) {
	var originators, lmsEvents, bankLegs []canonical.Event
	for _, e := range group {
		switch e.Source {
		case contracts.SourceOriginator:
			originators = append(originators, e)
		case contracts.SourceLMS:
			lmsEvents = append(lmsEvents, e)
		case contracts.SourceBank:
			bankLegs = append(bankLegs, e)
		}
	}
	// Sorted by canonical_id: the earliest-arriving record has no privileged
	// claim over a later one, so tie-breaking must not depend on ingest
	// order — canonical_id is derived from lineage, which is a stable,
	// content-addressed order.
	sort.Slice(originators, func(i, j int) bool { return originators[i].CanonicalID < originators[j].CanonicalID })
	sort.Slice(lmsEvents, func(i, j int) bool { return lmsEvents[i].CanonicalID < lmsEvents[j].CanonicalID })
	sort.Slice(bankLegs, func(i, j int) bool { return bankLegs[i].CanonicalID < bankLegs[j].CanonicalID })

	if len(originators) > 1 {
		for _, dup := range originators[1:] {
			r.decline(SubjectCanonicalEvent, dup.CanonicalID, LevelExact, DecisionDeclined,
				fmt.Sprintf("business event %s already has originator record %s; this one is a duplicate submission", beID, originators[0].CanonicalID),
				map[string]any{"canonical_id": dup.CanonicalID, "selected_canonical_id": originators[0].CanonicalID})
		}
	}
	if len(lmsEvents) > 1 {
		for _, dup := range lmsEvents[1:] {
			r.decline(SubjectCanonicalEvent, dup.CanonicalID, LevelExact, DecisionDeclined,
				fmt.Sprintf("business event %s already has LMS record %s; this one is a duplicate submission", beID, lmsEvents[0].CanonicalID),
				map[string]any{"canonical_id": dup.CanonicalID, "selected_canonical_id": lmsEvents[0].CanonicalID})
		}
	}

	var originator, lms *canonical.Event
	if len(originators) > 0 {
		originator = &originators[0]
	}
	if len(lmsEvents) > 0 {
		lms = &lmsEvents[0]
	}

	switch {
	case len(bankLegs) == 0:
		// No bank leg at all yet. Eligible for the unreferenced composite
		// search; if that finds nothing either, the originator (and LMS, if
		// present) fall through to level 3 as level-1/2 candidates with
		// nothing yet to trace — there was no bank-side candidate to
		// evaluate against at this stage.
		r.markCompositeEligible(beID)
		return

	case len(bankLegs) == 1:
		r.tryExact(beID, originator, lms, &bankLegs[0])

	default:
		r.tryReferencedComposite(beID, originator, lms, bankLegs)
	}
}

// tryExact evaluates level 1: one originator, at most one LMS, exactly one
// bank leg, all agreeing on amount, currency and canonical status, within the
// configured reconciliation window.
func (r *runner) tryExact(beID string, originator, lms *canonical.Event, bank *canonical.Event) {
	if originator == nil {
		r.decline(SubjectBusinessEvent, beID, LevelExact, DecisionDeclined,
			"a bank record references this business event but no originator instruction was found for it",
			map[string]any{"bank_canonical_id": bank.CanonicalID})
		return
	}

	var reasons []string
	evidence := map[string]any{
		"originator_canonical_id": originator.CanonicalID,
		"bank_canonical_id":       bank.CanonicalID,
		"originator_amount":       originator.Amount.String(),
		"bank_amount":             bank.Amount.String(),
		"originator_status":       originator.CanonicalStatus,
		"bank_status":             bank.CanonicalStatus,
	}
	if lms != nil {
		evidence["lms_canonical_id"] = lms.CanonicalID
		evidence["lms_amount"] = lms.Amount.String()
		evidence["lms_status"] = lms.CanonicalStatus
	}

	if !originator.Amount.Equal(bank.Amount) {
		reasons = append(reasons, fmt.Sprintf("originator amount %s does not equal bank amount %s", originator.Amount, bank.Amount))
	}
	if lms != nil && !originator.Amount.Equal(lms.Amount) {
		reasons = append(reasons, fmt.Sprintf("originator amount %s does not equal LMS amount %s", originator.Amount, lms.Amount))
	}
	if originator.Currency != bank.Currency {
		reasons = append(reasons, fmt.Sprintf("originator currency %s does not equal bank currency %s", originator.Currency, bank.Currency))
	}
	if !r.withinWindow(originator.BusinessDate, bank.BusinessDate) {
		reasons = append(reasons, fmt.Sprintf("bank record is dated %s, outside the reconciliation window of %s",
			bank.BusinessDate, originator.BusinessDate))
	}
	if originator.CanonicalStatus != bank.CanonicalStatus {
		reasons = append(reasons, fmt.Sprintf("originator status %s does not agree with bank status %s",
			originator.CanonicalStatus, bank.CanonicalStatus))
	}
	if lms != nil && lms.CanonicalStatus != originator.CanonicalStatus {
		reasons = append(reasons, fmt.Sprintf("LMS status %s does not agree with originator status %s",
			lms.CanonicalStatus, originator.CanonicalStatus))
	}

	if len(reasons) > 0 {
		evidence["reasons"] = reasons
		r.decline(SubjectBusinessEvent, beID, LevelExact, DecisionDeclined, strings.Join(reasons, "; "), evidence)
		return
	}

	members := []Member{{CanonicalID: originator.CanonicalID, Role: RoleOriginator}, {CanonicalID: bank.CanonicalID, Role: RoleBankLeg}}
	if lms != nil {
		members = append(members, Member{CanonicalID: lms.CanonicalID, Role: RoleLMS})
	}
	r.accept(LevelExact, beID, members, evidence)
}

// tryReferencedComposite evaluates level 2 for bank legs that all carry the
// instruction reference: the strongest corroboration signal there is, so
// acceptance needs only the arithmetic to hold, not a search.
func (r *runner) tryReferencedComposite(beID string, originator, lms *canonical.Event, legs []canonical.Event) {
	if originator == nil {
		var ids []string
		for _, l := range legs {
			ids = append(ids, l.CanonicalID)
		}
		r.decline(SubjectBusinessEvent, beID, LevelCompositeReferenced, DecisionDeclined,
			fmt.Sprintf("%d referenced bank legs but no originator instruction was found for this business event", len(legs)), map[string]any{"bank_canonical_ids": ids})
		return
	}

	sum := money.Zero
	legAmounts := make([]string, 0, len(legs))
	var legIDs []string
	for _, l := range legs {
		sum = sum.Add(l.Amount)
		legAmounts = append(legAmounts, l.Amount.String())
		legIDs = append(legIDs, l.CanonicalID)
	}
	evidence := map[string]any{
		"originator_canonical_id": originator.CanonicalID,
		"originator_amount":       originator.Amount.String(),
		"bank_canonical_ids":      legIDs,
		"bank_leg_amounts":        legAmounts,
		"leg_sum":                 sum.String(),
		"leg_count":               len(legs),
		"corroboration":           "every leg carries the instruction reference",
	}

	var reasons []string
	if !sum.Equal(originator.Amount) {
		reasons = append(reasons, fmt.Sprintf("%d referenced legs sum to %s, which does not equal the instruction amount %s", len(legs), sum, originator.Amount))
	}
	if lms != nil && !lms.Amount.Equal(originator.Amount) {
		reasons = append(reasons, fmt.Sprintf("LMS amount %s does not equal the instruction amount %s", lms.Amount, originator.Amount))
	}
	for _, l := range legs {
		if !r.withinWindow(originator.BusinessDate, l.BusinessDate) {
			reasons = append(reasons, fmt.Sprintf("leg %s is dated %s, outside the reconciliation window of %s", l.CanonicalID, l.BusinessDate, originator.BusinessDate))
		}
	}

	if len(reasons) > 0 {
		evidence["reasons"] = reasons
		r.decline(SubjectBusinessEvent, beID, LevelCompositeReferenced, DecisionDeclined, strings.Join(reasons, "; "), evidence)
		return
	}

	members := []Member{{CanonicalID: originator.CanonicalID, Role: RoleOriginator}}
	if lms != nil {
		members = append(members, Member{CanonicalID: lms.CanonicalID, Role: RoleLMS})
	}
	for _, l := range legs {
		members = append(members, Member{CanonicalID: l.CanonicalID, Role: RoleBankLeg})
	}
	r.accept(LevelCompositeReferenced, beID, members, evidence)
}

// withinWindow reports whether two business dates are within the ruleset's
// configured reconciliation window of one another.
func (r *runner) withinWindow(a, b string) bool {
	if a == b {
		return true
	}
	ta, err1 := time.Parse("2006-01-02", a)
	tb, err2 := time.Parse("2006-01-02", b)
	if err1 != nil || err2 != nil {
		return false
	}
	days := int(tb.Sub(ta).Hours() / 24)
	if days < 0 {
		days = -days
	}
	return days <= r.rules.Matching.WindowDays
}

func (r *runner) accept(level Level, beID string, members []Member, evidence map[string]any) {
	sort.Slice(members, func(i, j int) bool { return members[i].CanonicalID < members[j].CanonicalID })
	g := Group{
		GroupID:         groupID(level, members),
		Level:           level,
		BusinessEventID: beID,
		Members:         members,
		Evidence:        evidence,
	}
	r.result.Groups = append(r.result.Groups, g)
	for _, m := range members {
		r.matched[m.CanonicalID] = true
	}
}

func (r *runner) decline(subjectType SubjectType, subjectID string, level Level, decision Decision, detail string, evidence map[string]any) {
	if evidence == nil {
		evidence = map[string]any{}
	}
	r.result.Trace = append(r.result.Trace, TraceEntry{
		SubjectType: subjectType, SubjectID: subjectID, Level: level, Decision: decision, Detail: detail, Evidence: evidence,
	})
}

// groupID derives a match group's identity from its level and the sorted set
// of its members, so recomputing the same match from zero always produces
// the same id — the property `verify full` depends on.
func groupID(level Level, members []Member) string {
	var b strings.Builder
	b.WriteString(string(level))
	for _, m := range members {
		b.WriteByte('|')
		b.WriteString(m.CanonicalID)
	}
	sum := sha256.Sum256([]byte(b.String()))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return strings.ToLower(enc[:20])
}

func sortEvents(events []canonical.Event) { canonical.SortEvents(events) }
