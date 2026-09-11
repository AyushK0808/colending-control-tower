// Level 4: probable matching — brief §6 level 4 and the §6 critical rule.
//
// Disabled by default (matching.level4.enabled: false in the active
// ruleset). It runs, if enabled, strictly after levels 1–3 have already
// decided everything they can: it only ever looks at what Run would
// otherwise finalise as unresolved, and it can only move an event out of
// that set, never out of a level 1/2/3 acceptance. That ordering is what
// makes "toggling level 4 off leaves every Phase 1 number bit-identical" a
// structural property of this file rather than a claim about it — with the
// flag off, runLevel4 is never called at all, and every Phase 1 output
// (Groups formed at L1/L2, Pending, and the pre-level-4 Unresolved set) is
// produced by exactly the same code path as before this file existed.
//
// score >= accept_threshold auto-accepts, but is tagged L4_PROBABLE
// everywhere — never counted as, or confusable with, a Phase 1 deterministic
// match. propose_threshold <= score < accept_threshold becomes a
// match_proposal: a below-threshold or merely-proposed pair NEVER enters
// match_member on its own. Only an approver's explicit confirmation
// (ConfirmProposal) can do that — the brief's critical rule made an
// invariant a property test checks, not a comment.
package match

import (
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"colending/internal/canonical"
	"colending/internal/contracts"
	"colending/internal/money"
	"colending/internal/ruleset"
)

// jaroWinkler returns the Jaro-Winkler similarity of two strings in [0,1].
// A standard implementation: no external dependency, and the only place in
// this codebase approximate string matching happens, per brief §6 level 4's
// named feature.
func jaroWinkler(a, b string) float64 {
	j := jaro(a, b)
	if j <= 0 {
		return j
	}
	prefix := 0
	maxPrefix := 4
	for prefix < len(a) && prefix < len(b) && prefix < maxPrefix && a[prefix] == b[prefix] {
		prefix++
	}
	const scalingFactor = 0.1
	return j + float64(prefix)*scalingFactor*(1-j)
}

func jaro(a, b string) float64 {
	if a == b {
		return 1
	}
	la, lb := len(a), len(b)
	if la == 0 || lb == 0 {
		return 0
	}
	matchDistance := la
	if lb > matchDistance {
		matchDistance = lb
	}
	matchDistance = matchDistance/2 - 1
	if matchDistance < 0 {
		matchDistance = 0
	}

	aMatches := make([]bool, la)
	bMatches := make([]bool, lb)
	matches := 0
	for i := 0; i < la; i++ {
		start := i - matchDistance
		if start < 0 {
			start = 0
		}
		end := i + matchDistance + 1
		if end > lb {
			end = lb
		}
		for j := start; j < end; j++ {
			if bMatches[j] || a[i] != b[j] {
				continue
			}
			aMatches[i] = true
			bMatches[j] = true
			matches++
			break
		}
	}
	if matches == 0 {
		return 0
	}

	transpositions := 0
	k := 0
	for i := 0; i < la; i++ {
		if !aMatches[i] {
			continue
		}
		for !bMatches[k] {
			k++
		}
		if a[i] != b[k] {
			transpositions++
		}
		k++
	}
	m := float64(matches)
	return (m/float64(la) + m/float64(lb) + (m-float64(transpositions)/2)/m) / 3.0
}

// LevelProbable is brief §6 level 4. It is a distinct value from every
// Phase 1 level so a probable match can never be silently counted as one.
const LevelProbable Level = "L4_PROBABLE"

// DecisionProposed marks a trace entry for a pair that scored into the
// propose band: visible evidence, not a silent non-event.
const DecisionProposed Decision = "proposed"

// FeatureNames is the closed, ordered set of features the level-4 scorer
// reads — closed so a ruleset's weights map can be validated against it, and
// ordered so per-feature contribution is always displayed in the same order.
var FeatureNames = []string{
	"amount_delta_scaled", "date_delta_scaled", "partner_match",
	"jaro_winkler_ref", "normalised_ref_equal", "status_compatible",
}

// Proposal is one below-accept, at-or-above-propose scored pair — brief §6
// level 4's "score, contributing fields, and threshold" requirement made
// concrete.
type Proposal struct {
	ProposalID string
	CanonicalA string
	CanonicalB string
	Score      float64
	Features   map[string]float64
	Threshold  float64
}

// level4Features computes the closed feature set for one candidate pair.
// Every feature is scaled to [0,1] so the logistic model's weights are
// directly comparable to each other as "per-feature contribution".
func level4Features(a, b canonical.Event) map[string]float64 {
	amountDelta := a.Amount.Sub(b.Amount)
	if amountDelta.Cmp(money.Zero) < 0 {
		amountDelta = amountDelta.Neg()
	}
	denom := a.Amount
	if b.Amount.Cmp(denom) > 0 {
		denom = b.Amount
	}
	amountScaled := 0.0
	if !denom.IsZero() {
		amountScaled = clamp01(float64(amountDelta.Paise()) / float64(denom.Paise()))
	}

	dateDelta := dateDeltaDays(a.BusinessDate, b.BusinessDate)
	dateScaled := clamp01(float64(dateDelta) / 30.0)

	refA := bestRef(a)
	refB := bestRef(b)
	jw := jaroWinkler(normaliseRef(refA), normaliseRef(refB))

	normEqual := 0.0
	if refA != "" && normaliseRef(refA) == normaliseRef(refB) {
		normEqual = 1.0
	}

	partnerMatch := 0.0
	if a.Partner == b.Partner {
		partnerMatch = 1.0
	}

	statusCompatible := 0.0
	if statusesCompatible(a.CanonicalStatus, b.CanonicalStatus) {
		statusCompatible = 1.0
	}

	return map[string]float64{
		"amount_delta_scaled":  amountScaled,
		"date_delta_scaled":    dateScaled,
		"partner_match":        partnerMatch,
		"jaro_winkler_ref":     jw,
		"normalised_ref_equal": normEqual,
		"status_compatible":    statusCompatible,
	}
}

func bestRef(e canonical.Event) string {
	if e.ExternalRef != "" {
		return e.ExternalRef
	}
	if e.CounterpartyRef != "" {
		return e.CounterpartyRef
	}
	return e.PartnerLoanRef
}

func normaliseRef(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func statusesCompatible(a, b string) bool {
	if a == b {
		return true
	}
	// SUCCESS and PENDING can still describe the same underlying event at
	// different points in its lifecycle; FAILED and REVERSED are never
	// compatible with SUCCESS or with each other — those are the exact
	// disagreements brief §4's status_mismatch class exists to surface, and
	// level 4 must not paper over them.
	compatible := map[string]bool{"SUCCESS|PENDING": true, "PENDING|SUCCESS": true}
	return compatible[a+"|"+b]
}

func dateDeltaDays(a, b string) int {
	ta, err1 := time.Parse("2006-01-02", a)
	tb, err2 := time.Parse("2006-01-02", b)
	if err1 != nil || err2 != nil {
		return 999 // unparseable dates are maximally dissimilar, never a free pass
	}
	days := int(tb.Sub(ta).Hours() / 24)
	if days < 0 {
		days = -days
	}
	return days
}

func clamp01(f float64) float64 {
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

// Score applies the ruleset's logistic model to a feature vector: a plain
// weighted sum passed through the sigmoid, with the per-feature products
// returned alongside so "contributing fields" is something a caller can
// display, not just infer.
func score(cfg ruleset.Level4Config, features map[string]float64) (float64, map[string]float64) {
	z := cfg.Bias
	contributions := make(map[string]float64, len(FeatureNames))
	for _, name := range FeatureNames {
		w := cfg.Weights[name]
		v := features[name]
		contributions[name] = w * v
		z += w * v
	}
	return sigmoid(z), contributions
}

func sigmoid(z float64) float64 { return 1.0 / (1.0 + math.Exp(-z)) }

// level4MaxPartitionSize returns the bound on how many unresolved
// candidates a single (partner, business_date) partition may contribute to
// level 4's pairwise search. Without a partition-local bound, comparing
// every unresolved event against every other one system-wide is quadratic
// in the *whole* unresolved population — exactly the failure mode
// maxCandidatePoolSize/SkippedPartitions already guards against for
// composite search, and level 4's per-pair cost (several float features,
// including a Jaro-Winkler string comparison) is higher per comparison than
// composite's arithmetic, so the same discipline matters more here, not
// less.
//
// The bound is a ruleset value (matching.level4.max_partition_candidates),
// not a constant: it was 60, hard-coded, at the v1.0.0-freeze tag, and the
// Seed C cold run showed every real partition (66–111 candidates) exceeded
// it, leaving level 4 inert. See docs/SCORECARDS.md.
func level4MaxPartitionSize(cfg ruleset.Level4Config) int {
	if cfg.MaxPartitionCandidates > 0 {
		return cfg.MaxPartitionCandidates
	}
	return ruleset.DefaultLevel4MaxPartitionCandidates
}

type scoredPair struct {
	a, b     canonical.Event
	s        float64
	features map[string]float64
}

// runLevel4 re-examines exactly what levels 1–3 left in Unresolved. It never
// touches an event already in Groups or Pending, and with the flag off it is
// never called at all.
func (r *runner) runLevel4() {
	cfg := r.rules.Matching.Level4
	if !cfg.Enabled {
		return
	}

	// Partitioned by (partner, business_date), the same axis L2's
	// unreferenced composite search bounds its own candidate pool on — a
	// probable relationship between two records from different partners, or
	// far apart in time, is not a shape this level searches for at all.
	type partitionKey struct{ partner, businessDate string }
	partitions := map[partitionKey][]canonical.Event{}
	for _, u := range r.result.Unresolved {
		e, ok := r.byID[u.CanonicalID]
		if !ok {
			continue
		}
		key := partitionKey{e.Partner, e.BusinessDate}
		partitions[key] = append(partitions[key], e)
	}

	var keys []partitionKey
	for k := range partitions {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].partner != keys[j].partner {
			return keys[i].partner < keys[j].partner
		}
		return keys[i].businessDate < keys[j].businessDate
	})

	var scored []scoredPair
	for _, key := range keys {
		candidates := partitions[key]
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].CanonicalID < candidates[j].CanonicalID })
		if bound := level4MaxPartitionSize(cfg); len(candidates) > bound {
			r.result.SkippedPartitions = append(r.result.SkippedPartitions,
				fmt.Sprintf("level4:%s|%s (%d candidates > %d bound)", key.partner, key.businessDate, len(candidates), bound))
			continue
		}
		for i := range candidates {
			for j := i + 1; j < len(candidates); j++ {
				a, b := candidates[i], candidates[j]
				if a.Source == b.Source {
					continue // level 4 corroborates across sources, same as every level above it
				}
				feats := level4Features(a, b)
				s, _ := score(cfg, feats)
				if s < cfg.ProposeThreshold {
					continue // below any threshold: no evidence worth recording
				}
				scored = append(scored, scoredPair{a: a, b: b, s: s, features: feats})
			}
		}
	}
	// Highest-scoring pairs claimed first, ties broken by the stable
	// (canonical_id, canonical_id) order candidates were built in — a greedy
	// assignment, deterministic regardless of map iteration or goroutine
	// scheduling.
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].s != scored[j].s {
			return scored[i].s > scored[j].s
		}
		if scored[i].a.CanonicalID != scored[j].a.CanonicalID {
			return scored[i].a.CanonicalID < scored[j].a.CanonicalID
		}
		return scored[i].b.CanonicalID < scored[j].b.CanonicalID
	})

	consumed := map[string]bool{} // claimed by an accepted group or a proposal
	accepted := map[string]bool{} // left the unresolved set
	for _, p := range scored {
		if consumed[p.a.CanonicalID] || consumed[p.b.CanonicalID] {
			continue
		}
		// Deterministic policy gate, brief §6: a probable match may propose a
		// relationship between two records whose amounts differ — that is
		// often exactly the relationship an amount_mismatch exception is
		// about — but it may never auto-accept one. Reconciling unequal
		// amounts is a person's decision with the evidence in front of them,
		// not a score's. Found by the Seed C re-run after v1.0.0-freeze: at
		// accept_threshold 0.85 the model auto-accepted 54 amount-mismatch
		// pairs, because a ₹10 delta on ₹1 lakh scales to 0.0001 and the
		// amount feature cannot see it. See docs/SCORECARDS.md.
		autoAcceptable := p.a.Amount.Equal(p.b.Amount)
		switch {
		case p.s >= cfg.AcceptThreshold && autoAcceptable:
			roleA, roleB := roleFor(p.a), roleFor(p.b)
			members := []Member{{CanonicalID: p.a.CanonicalID, Role: roleA}, {CanonicalID: p.b.CanonicalID, Role: roleB}}
			sort.Slice(members, func(i, j int) bool { return members[i].CanonicalID < members[j].CanonicalID })
			g := Group{
				GroupID: groupID(LevelProbable, members),
				Level:   LevelProbable,
				Members: members,
				Evidence: map[string]any{
					"score": p.s, "features": p.features, "accept_threshold": cfg.AcceptThreshold,
				},
			}
			r.result.Groups = append(r.result.Groups, g)
			consumed[p.a.CanonicalID] = true
			consumed[p.b.CanonicalID] = true
			accepted[p.a.CanonicalID] = true
			accepted[p.b.CanonicalID] = true

		case p.s >= cfg.ProposeThreshold:
			r.result.Proposals = append(r.result.Proposals, Proposal{
				ProposalID: proposalID(p.a.CanonicalID, p.b.CanonicalID),
				CanonicalA: p.a.CanonicalID, CanonicalB: p.b.CanonicalID,
				Score: p.s, Features: p.features, Threshold: cfg.ProposeThreshold,
			})
			why := fmt.Sprintf("scored %.4f against %s, in [%.4f, %.4f) — requires an approver's confirmation, not auto-accepted",
				p.s, p.b.CanonicalID, cfg.ProposeThreshold, cfg.AcceptThreshold)
			if !autoAcceptable {
				why = fmt.Sprintf("scored %.4f against %s, above accept_threshold %.4f, but the amounts differ (%s vs %s) — a probable match never auto-reconciles unequal amounts; proposed for an approver",
					p.s, p.b.CanonicalID, cfg.AcceptThreshold, p.a.Amount, p.b.Amount)
			}
			r.decline(SubjectCanonicalEvent, p.a.CanonicalID, LevelProbable, DecisionProposed, why,
				map[string]any{"score": p.s, "features": p.features, "paired_with": p.b.CanonicalID, "amounts_equal": autoAcceptable})
			// A proposed pair is consumed too: one candidate, one proposal,
			// so an approver never sees the same event proposed twice.
			consumed[p.a.CanonicalID] = true
			consumed[p.b.CanonicalID] = true
		}
	}

	if len(accepted) == 0 {
		return
	}
	var remaining []UnresolvedState
	for _, u := range r.result.Unresolved {
		if !accepted[u.CanonicalID] {
			remaining = append(remaining, u)
		}
	}
	r.result.Unresolved = remaining
}

func roleFor(e canonical.Event) Role {
	switch e.Source {
	case contracts.SourceOriginator:
		return RoleOriginator
	case contracts.SourceLMS:
		return RoleLMS
	default:
		return RoleBankLeg
	}
}

func proposalID(a, b string) string {
	ids := []string{a, b}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte("L4_PROPOSAL|" + strings.Join(ids, "|")))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return strings.ToLower(enc[:20])
}
