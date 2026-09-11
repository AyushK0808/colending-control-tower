package evaluate

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/money"
)

// canonicalRow is the slice of canonical_event this package needs to score
// against ground truth.
type canonicalRow struct {
	CanonicalID     string
	BusinessEventID string
	ExternalRef     string
	Partner         string
	Source          string
	Amount          money.Amount
	ReconState      string
	Level           string // "" when not matched
	BatchKey        string
}

func fetchCanonicalRows(ctx context.Context, pool *pgxpool.Pool) ([]canonicalRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT ce.canonical_id, coalesce(ce.business_event_id,''), coalesce(ce.external_ref,''),
		       ce.partner_code, ce.source_system, ce.amount::text, ce.recon_state,
		       coalesce(mg.level,''), ce.batch_key
		FROM canonical_event ce
		LEFT JOIN match_member mm ON mm.canonical_id = ce.canonical_id
		LEFT JOIN match_group mg ON mg.match_group_id = mm.match_group_id`)
	if err != nil {
		return nil, fmt.Errorf("evaluate: reading canonical events: %w", err)
	}
	defer rows.Close()

	var out []canonicalRow
	for rows.Next() {
		var r canonicalRow
		var amountText string
		if err := rows.Scan(&r.CanonicalID, &r.BusinessEventID, &r.ExternalRef, &r.Partner, &r.Source,
			&amountText, &r.ReconState, &r.Level, &r.BatchKey); err != nil {
			return nil, err
		}
		amt, err := money.ParseDecimal(amountText)
		if err != nil {
			return nil, fmt.Errorf("evaluate: canonical event %s: unreadable amount %q: %w", r.CanonicalID, amountText, err)
		}
		r.Amount = amt
		out = append(out, r)
	}
	return out, rows.Err()
}

// batchAssertion is what this package needs from control_total_snapshot for
// the control-total-integrity measure — the most recent snapshot per batch.
type batchAssertion struct {
	BatchKey         string
	UnaccountedCount int
	UnaccountedTotal money.Amount
}

func fetchLatestControlTotals(ctx context.Context, pool *pgxpool.Pool) ([]batchAssertion, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT ON (batch_key) batch_key, unaccounted_count, unaccounted_total::text
		FROM control_total_snapshot
		ORDER BY batch_key, snapshotted_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("evaluate: reading control totals: %w", err)
	}
	defer rows.Close()

	var out []batchAssertion
	for rows.Next() {
		var b batchAssertion
		var total string
		if err := rows.Scan(&b.BatchKey, &b.UnaccountedCount, &total); err != nil {
			return nil, err
		}
		amt, err := money.ParseDecimal(total)
		if err != nil {
			return nil, fmt.Errorf("evaluate: batch %s: unreadable unaccounted total %q: %w", b.BatchKey, total, err)
		}
		b.UnaccountedTotal = amt
		out = append(out, b)
	}
	return out, rows.Err()
}

// exceptionMember is what this package needs from the M6 exception queue for
// the exception-coverage measure: one row per canonical event an open
// exception claims.
// probablePair is one match_proposal or accepted-L4 pair, keyed for
// comparison against the true cross-source relationship a shared
// business_event_id represents.
type probablePair struct{ A, B string }

func pairKey(a, b string) probablePair {
	if a > b {
		a, b = b, a
	}
	return probablePair{a, b}
}

func fetchProbableMatchPairs(ctx context.Context, pool *pgxpool.Pool) (map[probablePair]bool, error) {
	pairs := map[probablePair]bool{}

	rows, err := pool.Query(ctx, `SELECT canonical_id_a, canonical_id_b FROM match_proposal`)
	if err != nil {
		return nil, fmt.Errorf("evaluate: reading match_proposal: %w", err)
	}
	for rows.Next() {
		var a, b string
		if err := rows.Scan(&a, &b); err != nil {
			rows.Close()
			return nil, err
		}
		pairs[pairKey(a, b)] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows2, err := pool.Query(ctx, `
		SELECT mm.canonical_id, mg.match_group_id
		FROM match_member mm JOIN match_group mg ON mg.match_group_id = mm.match_group_id
		WHERE mg.level = 'L4_PROBABLE'`)
	if err != nil {
		return nil, fmt.Errorf("evaluate: reading L4_PROBABLE members: %w", err)
	}
	defer rows2.Close()
	byGroup := map[string][]string{}
	for rows2.Next() {
		var cid, gid string
		if err := rows2.Scan(&cid, &gid); err != nil {
			return nil, err
		}
		byGroup[gid] = append(byGroup[gid], cid)
	}
	for _, members := range byGroup {
		if len(members) == 2 {
			pairs[pairKey(members[0], members[1])] = true
		}
	}
	return pairs, rows2.Err()
}

// probableMatchStats computes brief §9's probable-match precision and
// recall directly from canonical_event's own business_event_id linkage —
// never from generator ground truth, which this package's Run already keeps
// isolated to the classes that need it. A "true relationship" here is a
// cross-source pair sharing a business_event_id that levels 1-3 did NOT
// already both resolve — i.e., a pair level 4 actually had the opportunity
// to find. Pairs L1/L2 already matched are excluded from the denominator:
// counting them would penalise level 4 for relationships it was never asked
// to look at.
func probableMatchStats(rows []canonicalRow, proposed map[probablePair]bool) (precision, recall *float64) {
	if len(proposed) == 0 {
		return nil, nil
	}
	byBusinessEvent := map[string][]canonicalRow{}
	byID := map[string]canonicalRow{}
	for _, r := range rows {
		byID[r.CanonicalID] = r
		if r.BusinessEventID != "" {
			byBusinessEvent[r.BusinessEventID] = append(byBusinessEvent[r.BusinessEventID], r)
		}
	}

	trueEligible := map[probablePair]bool{}
	for _, group := range byBusinessEvent {
		for i := 0; i < len(group); i++ {
			for j := i + 1; j < len(group); j++ {
				a, b := group[i], group[j]
				if a.Source == b.Source {
					continue
				}
				alreadyPhase1 := (a.Level == "L1_EXACT" || a.Level == "L2_COMPOSITE_REFERENCED" || a.Level == "L2_COMPOSITE_UNREFERENCED") &&
					(b.Level == "L1_EXACT" || b.Level == "L2_COMPOSITE_REFERENCED" || b.Level == "L2_COMPOSITE_UNREFERENCED")
				if alreadyPhase1 {
					continue
				}
				trueEligible[pairKey(a.CanonicalID, b.CanonicalID)] = true
			}
		}
	}

	correct := 0
	for p := range proposed {
		a, okA := byID[p.A]
		b, okB := byID[p.B]
		if okA && okB && a.BusinessEventID != "" && a.BusinessEventID == b.BusinessEventID {
			correct++
		}
	}
	prec := float64(correct) / float64(len(proposed))
	precision = &prec

	if len(trueEligible) > 0 {
		correctOfEligible := 0
		for p := range proposed {
			if trueEligible[p] {
				correctOfEligible++
			}
		}
		rec := float64(correctOfEligible) / float64(len(trueEligible))
		recall = &rec
	}
	return precision, recall
}

// fetchExceptionCoverage sums the open exceptions whose canonical event is
// still unresolved. The join to recon_state matters: an exception left open
// after its event was matched on a later run (a late arrival, or a level-4
// acceptance) is real and is reported separately (Level4Report.
// OpenExceptionsOnMatched), but it is not coverage of unresolved value —
// counting it once pushed this figure to 295 %.
func fetchExceptionCoverage(ctx context.Context, pool *pgxpool.Pool) (money.Amount, int, error) {
	var total, count int64
	var totalText string
	err := pool.QueryRow(ctx, `
		SELECT count(*), coalesce(sum(e.amount),0)::text
		FROM exception e
		JOIN exception_member em ON em.exception_id = e.exception_id
		JOIN canonical_event ce ON ce.canonical_id = em.member_id
		WHERE em.member_type = 'canonical_event' AND e.status != 'resolved'
		  AND ce.recon_state = 'unresolved'`).
		Scan(&total, &totalText)
	_ = count
	if err != nil {
		return money.Zero, 0, fmt.Errorf("evaluate: reading exception coverage: %w", err)
	}
	amt, err := money.ParseDecimal(totalText)
	if err != nil {
		return money.Zero, 0, fmt.Errorf("evaluate: unreadable exception coverage total %q: %w", totalText, err)
	}
	return amt, int(total), nil
}

// MeasureValue carries a count and an INR value side by side — every Phase 1
// measure the brief asks for names both, never one alone.
type MeasureValue struct {
	Count int    `json:"count"`
	INR   string `json:"inr"`
	// RateOfTotal is Count / the total candidate population, where that ratio
	// is meaningful for the measure (omitted otherwise).
	RateOfTotal *float64 `json:"rate_of_total,omitempty"`
}

// Phase1 is brief §9's six mandatory Phase 1 measures.
type Phase1 struct {
	ExactMatchRate        MeasureValue `json:"exact_match_rate"`
	CompositeMatchRate    MeasureValue `json:"composite_match_rate"`
	FalseMatchExposure    MeasureValue `json:"false_match_exposure"`
	ExceptionCoveragePct  float64      `json:"exception_coverage_pct"`
	StraightThroughRate   float64      `json:"straight_through_rate"`
	ControlTotalIntegrity struct {
		BalancedBatches   int    `json:"balanced_batches"`
		UnbalancedBatches int    `json:"unbalanced_batches"`
		UnaccountedINR    string `json:"unaccounted_inr"`
	} `json:"control_total_integrity"`
}

// Phase2 is brief §9's five Phase 2 measures. Every field stays null/zero
// until the milestone that produces it exists: probable-match precision and
// recall are M11 (logistic-regression level 4); classification quality and
// time-to-detect are M13. PerformanceAndCost does not depend on either — it
// is M7's run_metrics — so it is populated from M8 onward.
type Phase2 struct {
	ProbableMatchPrecision *float64 `json:"probable_match_precision"`
	ProbableMatchRecall    *float64 `json:"probable_match_recall"`
	ClassificationQuality  any      `json:"classification_quality"`
	TimeToDetect           any      `json:"time_to_detect"`
	PerformanceAndCost     any      `json:"performance_and_cost,omitempty"`
	// Level4 breaks the probable-match figures down the way a reviewer of
	// model risk needs them: what was auto-accepted, what was only proposed,
	// and how precise the auto-accepts alone were. Added after the Seed C
	// re-run, where the blended precision above hid the accept set's own
	// precision behind a blend with every proposal.
	Level4 *Level4Report `json:"level4,omitempty"`
}

// Level4Report is the phase-2 breakdown of brief §6 level 4's output.
type Level4Report struct {
	AutoAcceptedGroups      int      `json:"auto_accepted_groups"`
	AutoAcceptedEvents      int      `json:"auto_accepted_events"`
	AutoAcceptedINR         string   `json:"auto_accepted_inr"`
	AutoAcceptPrecision     *float64 `json:"auto_accept_precision"` // share of labelled accepted pairs sharing a business_event_id
	AutoAcceptedUnlabelled  int      `json:"auto_accepted_pairs_with_unlabelled_side"`
	AutoAcceptedCrossEvent  int      `json:"auto_accepted_pairs_across_business_events"` // false matches at level 4
	ProposalsPending        int      `json:"proposals_pending"`
	ProposalsConfirmed      int      `json:"proposals_confirmed"`
	OpenExceptionsOnMatched int      `json:"open_exceptions_on_matched_events"`
	OpenExceptionsINR       string   `json:"open_exceptions_on_matched_events_inr"`
}

// Scorecard is scorecard.json.
type Scorecard struct {
	Seed        string `json:"seed"`
	GeneratedAt string `json:"generated_at"`
	Phase1      Phase1 `json:"phase1"`
	Phase2      Phase2 `json:"phase2"`
}

// FalseMatch is one row of false-matches.jsonl: a ground-truth-breaking
// subject that nonetheless ended up recon_state = 'matched'.
type FalseMatch struct {
	Subject      string `json:"subject"`
	AnomalyClass string `json:"anomaly_class"`
	CanonicalID  string `json:"canonical_id"`
	Partner      string `json:"partner"`
	AmountINR    string `json:"amount_inr"`
}

// UnresolvedRow is one row of unresolved.jsonl.
type UnresolvedRow struct {
	CanonicalID     string `json:"canonical_id"`
	BusinessEventID string `json:"business_event_id,omitempty"`
	Partner         string `json:"partner"`
	AmountINR       string `json:"amount_inr"`
	GroundTruth     string `json:"ground_truth_class,omitempty"`
}

// FailedCase is one row of failed-cases.jsonl: a ground-truth subject whose
// outcome disagreed with what its class predicts, false matches included.
type FailedCase struct {
	Subject      string `json:"subject"`
	AnomalyClass string `json:"anomaly_class"`
	Expected     string `json:"expected"`
	Got          string `json:"got"`
	Detail       string `json:"detail"`
}

// ConfusionMatrix is confusion-matrix.json: for every anomaly class, how its
// subjects' canonical events actually ended up.
type ConfusionMatrix map[string]map[string]int // class -> recon_state -> count

// PerformanceAndCost is the one Phase 2 §9 measure this package can honestly
// populate before M11-M13 exist: brief §9's "dataset size, run time, peak
// memory, test environment", read from M7's run_metrics table rather than
// re-measured here.
type PerformanceAndCost struct {
	Runs             int    `json:"runs"`
	TotalDatasetSize int    `json:"total_dataset_size"`
	TotalRunTimeMS   int64  `json:"total_run_time_ms"`
	PeakMemoryBytes  int64  `json:"peak_memory_bytes"`
	TestEnvironment  string `json:"test_environment"`
}

func fetchPerformanceAndCost(ctx context.Context, pool *pgxpool.Pool) (*PerformanceAndCost, error) {
	var p PerformanceAndCost
	err := pool.QueryRow(ctx, `
		SELECT count(*), coalesce(sum(dataset_size),0), coalesce(sum(wall_ms),0), coalesce(max(mem_high_water_bytes),0)
		FROM run_metrics`).Scan(&p.Runs, &p.TotalDatasetSize, &p.TotalRunTimeMS, &p.PeakMemoryBytes)
	if err != nil {
		return nil, fmt.Errorf("evaluate: reading run_metrics: %w", err)
	}
	if p.Runs == 0 {
		return nil, nil
	}
	var goVersion, os_, arch string
	var cpu int
	if err := pool.QueryRow(ctx, `
		SELECT go_version, os, arch, cpu_count FROM run_metrics ORDER BY recorded_at DESC LIMIT 1`).
		Scan(&goVersion, &os_, &arch, &cpu); err == nil {
		p.TestEnvironment = fmt.Sprintf("%s %s/%s, %d CPU(s)", goVersion, os_, arch, cpu)
	}
	return &p, nil
}

// Result is everything Run produces.
type Result struct {
	Scorecard       Scorecard
	ConfusionMatrix ConfusionMatrix
	FalseMatches    []FalseMatch
	Unresolved      []UnresolvedRow
	FailedCases     []FailedCase
}

// Run scores the live database's reconciliation state against ground truth.
// It is the one place in this codebase permitted to read ground truth.
func Run(ctx context.Context, pool *pgxpool.Pool, seedName string, truth []Entry, now string) (Result, error) {
	rows, err := fetchCanonicalRows(ctx, pool)
	if err != nil {
		return Result{}, err
	}
	batches, err := fetchLatestControlTotals(ctx, pool)
	if err != nil {
		return Result{}, err
	}
	coverageINR, _, err := fetchExceptionCoverage(ctx, pool)
	if err != nil {
		return Result{}, err
	}

	byBusinessEvent := map[string][]canonicalRow{}
	byExternalRef := map[string][]canonicalRow{}
	for _, r := range rows {
		if r.BusinessEventID != "" {
			byBusinessEvent[r.BusinessEventID] = append(byBusinessEvent[r.BusinessEventID], r)
		}
		if r.ExternalRef != "" {
			byExternalRef[r.ExternalRef] = append(byExternalRef[r.ExternalRef], r)
		}
	}

	res := Result{ConfusionMatrix: ConfusionMatrix{}}

	// --- Exact / composite match rate --------------------------------------
	var exactCount, compositeCount, matchedCount int
	exactINR, compositeINR := money.Zero, money.Zero
	for _, r := range rows {
		if r.ReconState != "matched" {
			continue
		}
		// Straight-through is a Phase 1 measure: deterministic levels only.
		// An L4_PROBABLE acceptance is reported in the phase2 block and must
		// never raise this figure — found the hard way on the Seed C re-run,
		// where counting it lifted straight-through from 84.8 % to 94.8 %.
		if r.Level != "L4_PROBABLE" {
			matchedCount++
		}
		switch r.Level {
		case "L1_EXACT":
			exactCount++
			exactINR = exactINR.Add(r.Amount)
		case "L2_COMPOSITE_REFERENCED", "L2_COMPOSITE_UNREFERENCED":
			compositeCount++
			compositeINR = compositeINR.Add(r.Amount)
		}
	}
	total := len(rows)
	res.Scorecard.Phase1.ExactMatchRate = rateMeasure(exactCount, exactINR, total)
	res.Scorecard.Phase1.CompositeMatchRate = rateMeasure(compositeCount, compositeINR, total)
	if total > 0 {
		res.Scorecard.Phase1.StraightThroughRate = float64(matchedCount) / float64(total)
	}

	// --- False-match exposure, confusion matrix, unresolved, failed cases --
	falseINR := money.Zero
	for _, e := range truth {
		var matches []canonicalRow
		switch e.AnomalyClass {
		case ClassDecoy:
			matches = byExternalRef[e.Subject]
		case ClassControlTotal:
			// Batch-level; scored separately below via control_total_snapshot,
			// not through canonical rows.
			continue
		default:
			matches = byBusinessEvent[e.Subject]
		}
		for _, m := range matches {
			if res.ConfusionMatrix[e.AnomalyClass] == nil {
				res.ConfusionMatrix[e.AnomalyClass] = map[string]int{}
			}
			res.ConfusionMatrix[e.AnomalyClass][m.ReconState]++
		}
		if !IsBreaking(e.AnomalyClass) {
			continue
		}
		for _, m := range matches {
			if m.ReconState != "matched" {
				continue
			}
			falseINR = falseINR.Add(m.Amount)
			res.FalseMatches = append(res.FalseMatches, FalseMatch{
				Subject: e.Subject, AnomalyClass: e.AnomalyClass, CanonicalID: m.CanonicalID,
				Partner: m.Partner, AmountINR: m.Amount.String(),
			})
			res.FailedCases = append(res.FailedCases, FailedCase{
				Subject: e.Subject, AnomalyClass: e.AnomalyClass,
				Expected: "not matched (ground truth: " + e.Description + ")", Got: "matched",
				Detail: fmt.Sprintf("canonical_id %s ended up recon_state=matched despite a %s ground-truth label", m.CanonicalID, e.AnomalyClass),
			})
		}
	}
	res.Scorecard.Phase1.FalseMatchExposure = MeasureValue{Count: len(res.FalseMatches), INR: falseINR.String()}

	// --- Unresolved rows -----------------------------------------------
	gtByBusinessEvent := map[string]string{}
	for _, e := range truth {
		if e.AnomalyClass != ClassControlTotal && e.AnomalyClass != ClassDecoy {
			gtByBusinessEvent[e.Subject] = e.AnomalyClass
		}
	}
	for _, r := range rows {
		if r.ReconState != "unresolved" {
			continue
		}
		res.Unresolved = append(res.Unresolved, UnresolvedRow{
			CanonicalID: r.CanonicalID, BusinessEventID: r.BusinessEventID, Partner: r.Partner,
			AmountINR: r.Amount.String(), GroundTruth: gtByBusinessEvent[r.BusinessEventID],
		})
	}

	// --- Exception coverage: unresolved INR vs INR the exception queue owns
	unresolvedINR := money.Zero
	for _, r := range rows {
		if r.ReconState == "unresolved" {
			unresolvedINR = unresolvedINR.Add(r.Amount)
		}
	}
	if !unresolvedINR.IsZero() {
		cov, _ := ratio(coverageINR, unresolvedINR)
		res.Scorecard.Phase1.ExceptionCoveragePct = cov
	} else {
		res.Scorecard.Phase1.ExceptionCoveragePct = 1.0 // nothing unresolved; vacuously fully covered
	}

	// --- Control-total integrity ----------------------------------------
	unaccountedTotal := money.Zero
	balanced, unbalanced := 0, 0
	for _, b := range batches {
		if b.UnaccountedCount == 0 && b.UnaccountedTotal.IsZero() {
			balanced++
			continue
		}
		unbalanced++
		unaccountedTotal = unaccountedTotal.Add(b.UnaccountedTotal)
		res.FailedCases = append(res.FailedCases, FailedCase{
			Subject: b.BatchKey, AnomalyClass: ClassControlTotal,
			Expected: "unaccounted_count = 0", Got: fmt.Sprintf("unaccounted_count = %d", b.UnaccountedCount),
			Detail: fmt.Sprintf("batch %s: unaccounted total %s", b.BatchKey, b.UnaccountedTotal),
		})
	}
	res.Scorecard.Phase1.ControlTotalIntegrity.BalancedBatches = balanced
	res.Scorecard.Phase1.ControlTotalIntegrity.UnbalancedBatches = unbalanced
	res.Scorecard.Phase1.ControlTotalIntegrity.UnaccountedINR = unaccountedTotal.String()

	if perf, err := fetchPerformanceAndCost(ctx, pool); err == nil && perf != nil {
		res.Scorecard.Phase2.PerformanceAndCost = perf
	}

	// M11: probable-match precision/recall, present only once level 4 has
	// actually produced a proposal or an accepted L4_PROBABLE group —
	// null while the feature is unused, never a fabricated 0.
	if proposed, err := fetchProbableMatchPairs(ctx, pool); err == nil {
		precision, recall := probableMatchStats(rows, proposed)
		res.Scorecard.Phase2.ProbableMatchPrecision = precision
		res.Scorecard.Phase2.ProbableMatchRecall = recall
	}
	if l4, err := fetchLevel4Report(ctx, pool, rows); err == nil && l4 != nil {
		res.Scorecard.Phase2.Level4 = l4
	}

	res.Scorecard.Seed = seedName
	res.Scorecard.GeneratedAt = now

	sort.Slice(res.FalseMatches, func(i, j int) bool { return res.FalseMatches[i].Subject < res.FalseMatches[j].Subject })
	sort.Slice(res.Unresolved, func(i, j int) bool { return res.Unresolved[i].CanonicalID < res.Unresolved[j].CanonicalID })
	sort.Slice(res.FailedCases, func(i, j int) bool { return res.FailedCases[i].Subject < res.FailedCases[j].Subject })

	return res, nil
}

func rateMeasure(count int, inr money.Amount, total int) MeasureValue {
	m := MeasureValue{Count: count, INR: inr.String()}
	if total > 0 {
		r := float64(count) / float64(total)
		m.RateOfTotal = &r
	}
	return m
}

// ratio divides two money.Amount values as a float — a reporting ratio, never
// a financial value in its own right, which is why this is the one place in
// this package float division is used at all.
func ratio(numerator, denominator money.Amount) (float64, bool) {
	if denominator.IsZero() {
		return 0, false
	}
	return float64(numerator.Paise()) / float64(denominator.Paise()), true
}

// fetchLevel4Report breaks level 4's output down. Nil when level 4 has
// produced nothing, so a baseline scorecard carries no empty block.
func fetchLevel4Report(ctx context.Context, pool *pgxpool.Pool, rows []canonicalRow) (*Level4Report, error) {
	byID := make(map[string]canonicalRow, len(rows))
	for _, r := range rows {
		byID[r.CanonicalID] = r
	}

	grp, err := pool.Query(ctx, `
		SELECT mg.match_group_id, mm.canonical_id
		FROM match_group mg JOIN match_member mm ON mm.match_group_id = mg.match_group_id
		WHERE mg.level = 'L4_PROBABLE' ORDER BY mg.match_group_id, mm.canonical_id`)
	if err != nil {
		return nil, err
	}
	members := map[string][]string{}
	for grp.Next() {
		var g, c string
		if err := grp.Scan(&g, &c); err != nil {
			grp.Close()
			return nil, err
		}
		members[g] = append(members[g], c)
	}
	grp.Close()

	rep := &Level4Report{}
	inr := money.Zero
	correct := 0
	for _, ids := range members {
		rep.AutoAcceptedGroups++
		rep.AutoAcceptedEvents += len(ids)
		for _, id := range ids {
			inr = inr.Add(byID[id].Amount)
		}
		if len(ids) != 2 {
			continue
		}
		a, b := byID[ids[0]], byID[ids[1]]
		switch {
		case a.BusinessEventID == "" || b.BusinessEventID == "":
			rep.AutoAcceptedUnlabelled++
		case a.BusinessEventID == b.BusinessEventID:
			correct++
		default:
			rep.AutoAcceptedCrossEvent++
		}
	}
	rep.AutoAcceptedINR = inr.String()
	if labelled := correct + rep.AutoAcceptedCrossEvent; labelled > 0 {
		p := float64(correct) / float64(labelled)
		rep.AutoAcceptPrecision = &p
	}

	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status='pending'), count(*) FILTER (WHERE status='confirmed') FROM match_proposal`).
		Scan(&rep.ProposalsPending, &rep.ProposalsConfirmed); err != nil {
		return nil, err
	}
	if err := pool.QueryRow(ctx, `
		SELECT count(*), coalesce(sum(e.amount),0)::text
		FROM exception e
		JOIN exception_member em ON em.exception_id = e.exception_id
		JOIN canonical_event ce ON ce.canonical_id = em.member_id
		WHERE em.member_type = 'canonical_event' AND e.status NOT IN ('resolved','overridden') AND ce.recon_state = 'matched'`).
		Scan(&rep.OpenExceptionsOnMatched, &rep.OpenExceptionsINR); err != nil {
		return nil, err
	}

	if rep.AutoAcceptedGroups == 0 && rep.ProposalsPending == 0 && rep.ProposalsConfirmed == 0 {
		return nil, nil
	}
	return rep, nil
}
