package match

import (
	"fmt"
	"sort"

	"colending/internal/canonical"
	"colending/internal/contracts"
	"colending/internal/money"
)

// candidateEligible marks a business event id whose group had zero bank legs
// — meaning level 1 and the referenced flavour of level 2 never had anything
// to evaluate against — so its originator instruction is a legitimate
// candidate for the unreferenced composite search. A business event whose
// bank leg(s) existed but were declined is deliberately NOT re-entered here:
// that is a specific, already-explained discrepancy, not an invitation to
// go looking for some other combination that happens to sum correctly.
func (r *runner) markCompositeEligible(beID string) {
	if r.compositeEligible == nil {
		r.compositeEligible = map[string]bool{}
	}
	r.compositeEligible[beID] = true
}

// matchUnreferencedComposites searches for splits (one instruction, several
// unreferenced bank legs) and net settlements (several instructions, one
// unreferenced bank leg) within (partner, business_date) partitions, widened
// by the ruleset's configured window.
func (r *runner) matchUnreferencedComposites(events []canonical.Event, noBusinessEvent []canonical.Event) {
	lmsByBusinessEvent := map[string]*canonical.Event{}
	for i := range events {
		e := &events[i]
		if e.Source == contracts.SourceLMS && e.BusinessEventID != "" {
			lmsByBusinessEvent[e.BusinessEventID] = e
		}
	}

	var instructions []canonical.Event
	for _, e := range events {
		if e.Source == contracts.SourceOriginator && e.BusinessEventID != "" && r.compositeEligible[e.BusinessEventID] {
			instructions = append(instructions, e)
		}
	}
	var unrefLegs []canonical.Event
	for _, e := range noBusinessEvent {
		if e.Source == contracts.SourceBank {
			unrefLegs = append(unrefLegs, e)
		}
	}

	partitionKeys := distinctPartitions(instructions, unrefLegs)
	for _, key := range partitionKeys {
		r.matchPartition(key, instructions, unrefLegs, lmsByBusinessEvent)
	}
}

type partitionKey struct {
	partner string
	date    string
}

// distinctPartitions returns every (partner, business_date) pair present in
// either pool, sorted — the fixed order every composite search proceeds in.
func distinctPartitions(instructions, legs []canonical.Event) []partitionKey {
	seen := map[partitionKey]bool{}
	for _, e := range instructions {
		seen[partitionKey{e.Partner, e.BusinessDate}] = true
	}
	for _, e := range legs {
		seen[partitionKey{e.Partner, e.BusinessDate}] = true
	}
	keys := make([]partitionKey, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].partner != keys[j].partner {
			return keys[i].partner < keys[j].partner
		}
		return keys[i].date < keys[j].date
	})
	return keys
}

// matchPartition runs both composite directions for one (partner, date)
// partition, widened by the ruleset's window.
func (r *runner) matchPartition(key partitionKey, allInstructions, allLegs []canonical.Event, lmsByBE map[string]*canonical.Event) {
	pool := func(events []canonical.Event) []canonical.Event {
		var out []canonical.Event
		for _, e := range events {
			if e.Partner != key.partner || r.matched[e.CanonicalID] {
				continue
			}
			if !r.withinWindow(key.date, e.BusinessDate) {
				continue
			}
			out = append(out, e)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].CanonicalID < out[j].CanonicalID })
		return out
	}

	instructions := pool(allInstructions)
	legs := pool(allLegs)

	if len(instructions)+len(legs) > maxCandidatePoolSize {
		r.result.SkippedPartitions = append(r.result.SkippedPartitions,
			fmt.Sprintf("%s/%s (%d candidates, bound %d)", key.partner, key.date, len(instructions)+len(legs), maxCandidatePoolSize))
		return
	}

	// Direction A: several unreferenced legs summing to one instruction — an
	// unreferenced split.
	for _, inst := range instructions {
		if r.matched[inst.CanonicalID] {
			continue
		}
		available := unmatchedOf(legs, r.matched)
		inst := inst
		r.tryComposite(inst.BusinessEventID, SubjectBusinessEvent, inst.BusinessEventID,
			&inst, lmsByBE[inst.BusinessEventID], available, nil, lmsByBE)
	}

	// Direction B: several unmatched instructions summing to one unreferenced
	// leg — a net settlement.
	for _, leg := range legs {
		if r.matched[leg.CanonicalID] {
			continue
		}
		available := unmatchedOf(instructions, r.matched)
		leg := leg
		r.tryComposite(leg.CanonicalID, SubjectCanonicalEvent, "", nil, nil, available, &leg, lmsByBE)
	}
}

func unmatchedOf(events []canonical.Event, matched map[string]bool) []canonical.Event {
	var out []canonical.Event
	for _, e := range events {
		if !matched[e.CanonicalID] {
			out = append(out, e)
		}
	}
	return out
}

// tryComposite searches for a corroborated subset that sums to a single
// target — either several bank legs summing to one instruction (leg is nil,
// originator/lms name the target and candidates are legs) or several
// instructions summing to one bank leg (leg names the target, candidates are
// instructions, originator/lms are nil and each chosen instruction's own LMS
// sibling is looked up via lmsByBE instead).
func (r *runner) tryComposite(traceSubjectID string, subjectType SubjectType, beID string,
	originator, lms *canonical.Event, candidates []canonical.Event, leg *canonical.Event,
	lmsByBE map[string]*canonical.Event) {

	var target money.Amount
	var level Level = LevelCompositeUnreferenced
	if leg != nil {
		target = leg.Amount
	} else {
		target = originator.Amount
	}

	maxSize := r.rules.Matching.MaxFanOut
	sorted, subsets := findSubsets(candidates, target, 2, maxSize, 2)

	if len(subsets) == 0 {
		what := "instructions"
		if leg == nil {
			what = "unreferenced bank legs"
		}
		r.decline(subjectType, traceSubjectID, level, DecisionDeclined,
			fmt.Sprintf("no combination of up to %d %s within this partner and business date sums to %s", maxSize, what, target), map[string]any{
				"target":          target.String(),
				"candidate_count": len(candidates),
			})
		return
	}

	// Indices in subsets are positions in `sorted` — the exact order the
	// search walked — never in the caller's own candidates slice, whose
	// order the search does not use.
	chosen := selectByCanonicalID(sorted, subsets[0])

	// Never trust the search blindly: verify the arithmetic it claims to
	// have found before doing anything else with the result. A subset-sum
	// implementation is exactly the kind of code this system exists to hold
	// to that standard, not exempt itself from it.
	sum := money.Zero
	var chosenIDs, chosenAmounts []string
	for _, c := range chosen {
		sum = sum.Add(c.Amount)
		chosenIDs = append(chosenIDs, c.CanonicalID)
		chosenAmounts = append(chosenAmounts, c.Amount.String())
	}
	if !sum.Equal(target) {
		panic(fmt.Sprintf("match: internal invariant violated — findSubsets returned a combination summing to %s for target %s (members: %v)",
			sum, target, chosenIDs))
	}

	ambiguous := len(subsets) > 1
	corroborated := !ambiguous && len(chosen) <= r.rules.Matching.UnreferencedCorroborationMaxFanOut

	evidence := map[string]any{
		"target":               target.String(),
		"member_count":         len(chosen),
		"member_canonical_ids": chosenIDs,
		"member_amounts":       chosenAmounts,
	}
	if leg != nil {
		evidence["bank_canonical_id"] = leg.CanonicalID
	} else {
		evidence["originator_canonical_id"] = originator.CanonicalID
	}

	if ambiguous {
		evidence["ambiguous"] = true
		r.decline(subjectType, traceSubjectID, level, DecisionDeclined,
			fmt.Sprintf("more than one combination of candidates sums to %s; declined as ambiguous rather than guessed", target), evidence)
		return
	}
	if !corroborated {
		evidence["corroboration"] = fmt.Sprintf("fan-out %d exceeds the corroboration bound of %d", len(chosen), r.rules.Matching.UnreferencedCorroborationMaxFanOut)
		r.decline(subjectType, traceSubjectID, level, DecisionPossibleComposite,
			fmt.Sprintf("%d candidates sum exactly to %s but exceed the corroboration bound; possible composite, not accepted", len(chosen), target), evidence)
		return
	}
	evidence["corroboration"] = fmt.Sprintf("fan-out %d is within the corroboration bound of %d", len(chosen), r.rules.Matching.UnreferencedCorroborationMaxFanOut)

	var members []Member
	if leg != nil {
		for _, c := range chosen {
			members = append(members, Member{CanonicalID: c.CanonicalID, Role: RoleOriginator})
			if l := lmsByBE[c.BusinessEventID]; l != nil {
				members = append(members, Member{CanonicalID: l.CanonicalID, Role: RoleLMS})
			}
		}
		members = append(members, Member{CanonicalID: leg.CanonicalID, Role: RoleBankLeg})
	} else {
		members = append(members, Member{CanonicalID: originator.CanonicalID, Role: RoleOriginator})
		if lms != nil {
			members = append(members, Member{CanonicalID: lms.CanonicalID, Role: RoleLMS})
		}
		for _, c := range chosen {
			members = append(members, Member{CanonicalID: c.CanonicalID, Role: RoleBankLeg})
		}
	}
	r.accept(level, beID, members, evidence)
}

// selectByCanonicalID resolves indices — positions in the exact slice
// findSubsets searched, i.e. its returned `sorted` value — into events.
// Passing any other slice here silently returns the wrong events, since
// nothing about an index alone identifies which ordering it belongs to.
func selectByCanonicalID(searched []canonical.Event, indices []int) []canonical.Event {
	out := make([]canonical.Event, 0, len(indices))
	for _, i := range indices {
		out = append(out, searched[i])
	}
	return out
}

// findSubsets enumerates exact-sum subsets of candidates (sized minSize..
// maxSize) equal to target, stopping once limit distinct subsets have been
// found — the caller only needs to know whether the answer is unique. It
// returns both the subsets (as index lists) and the sorted slice those
// indices index into — the caller must resolve them against that slice, not
// against its own copy of candidates, whose order the search does not use.
//
// Search order is fixed: candidates sorted descending by amount (so the
// dominant pruning check — running sum already exceeds target — fires as
// early as possible), ties broken by canonical_id. Combined with the
// per-partition candidate-pool bound, this keeps the search fast on every
// realistic population without needing a value-indexed DP: a partition here
// holds a few dozen candidates at most, never the whole day's population.
func findSubsets(candidates []canonical.Event, target money.Amount, minSize, maxSize, limit int) ([]canonical.Event, [][]int) {
	sorted := append([]canonical.Event(nil), candidates...)
	sort.Slice(sorted, func(i, j int) bool {
		if c := sorted[i].Amount.Cmp(sorted[j].Amount); c != 0 {
			return c > 0
		}
		return sorted[i].CanonicalID < sorted[j].CanonicalID
	})

	var results [][]int
	var chosen []int

	var search func(start int, sum money.Amount)
	search = func(start int, sum money.Amount) {
		if len(results) >= limit {
			return
		}
		if len(chosen) >= minSize && sum.Equal(target) {
			cp := append([]int(nil), chosen...)
			results = append(results, cp)
			return // every further addition is positive; no need to go deeper
		}
		if len(chosen) >= maxSize {
			return
		}
		for i := start; i < len(sorted); i++ {
			newSum := sum.Add(sorted[i].Amount)
			if newSum.Cmp(target) > 0 {
				continue // sorted descending: later candidates are <= this one, but amounts are not monotonic enough to break here safely, so continue rather than return
			}
			chosen = append(chosen, i)
			search(i+1, newSum)
			chosen = chosen[:len(chosen)-1]
			if len(results) >= limit {
				return
			}
		}
	}
	search(0, money.Zero)
	return sorted, results
}
