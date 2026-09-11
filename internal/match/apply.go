package match

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/canonical"
	"colending/internal/money"
	"colending/internal/ruleset"
)

// pageSize bounds how many state transitions are written per transaction.
// Brief §6 requires every transition to write its audit_log row in the same
// transaction as the state change — not one row per run — so a full seed's
// worth of transitions is paged into several transactions rather than one
// unbounded one.
const pageSize = 500

// Report is what one reconciliation run did.
type Report struct {
	RunID             string
	RuleVersion       string
	CandidateCount    int
	GroupsFormed      map[Level]int
	NewlyPending      int
	NewlyUnresolved   int
	TraceWritten      int
	SkippedPartitions []string
	// ProposalsWritten is brief §6 level 4's match_proposal count for this
	// run — always 0 when matching.level4.enabled is false.
	ProposalsWritten int
	// Assertion is the control-equation check result, per batch.
	Assertion AssertionResult
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "reconciliation run %s under rule version %s\n", r.RunID, short(r.RuleVersion))
	fmt.Fprintf(&b, "  candidates       %d canonical events evaluated\n", r.CandidateCount)
	for _, l := range []Level{LevelExact, LevelCompositeReferenced, LevelCompositeUnreferenced} {
		if n := r.GroupsFormed[l]; n > 0 {
			fmt.Fprintf(&b, "  %-16s %d groups formed\n", string(l), n)
		}
	}
	fmt.Fprintf(&b, "  pending          %d newly pending\n", r.NewlyPending)
	fmt.Fprintf(&b, "  unresolved       %d newly unresolved\n", r.NewlyUnresolved)
	if len(r.SkippedPartitions) > 0 {
		fmt.Fprintf(&b, "  skipped          %d partition(s) exceeded the candidate-pool bound:\n", len(r.SkippedPartitions))
		for _, p := range r.SkippedPartitions {
			fmt.Fprintf(&b, "                   %s\n", p)
		}
	}
	fmt.Fprint(&b, r.Assertion.String())
	return b.String()
}

// Run fetches every canonical event not yet matched, evaluates it with the
// pure matcher, and persists the result: match groups and members, recon_state
// transitions (each with its own audit_log row in the same transaction), the
// why-declined trace, and a control-total snapshot per touched batch.
//
// businessDate is informational only — recorded on recon_run for reporting —
// not a filter on the candidate set. Composite candidates can legitimately
// share a business date other than the one an operator is focused on
// reviewing, and this build's window_days default of 0 already keeps
// candidate pools to the events that matter; filtering the *input* by date
// would silently exclude legitimate composite counterparts rather than
// merely scope the report.
func Reconcile(ctx context.Context, pool *pgxpool.Pool, rules ruleset.Rules, ruleVersion, actor string, businessDate *string, now time.Time) (Report, error) {
	if actor == "" {
		return Report{}, errors.New("match: actor is required — the audit chain records who reconciled")
	}

	runID := RunID(now, ruleVersion)
	if _, err := pool.Exec(ctx, `
		INSERT INTO recon_run (run_id, started_at, actor, business_date, rule_version)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (run_id) DO NOTHING`,
		runID, now, actor, businessDate, ruleVersion); err != nil {
		return Report{}, fmt.Errorf("match: opening run: %w", err)
	}

	events, err := fetchCandidates(ctx, pool)
	if err != nil {
		return Report{}, err
	}

	result, err := Run(events, rules, now)
	if err != nil {
		return Report{}, err
	}

	rep := Report{
		RunID: runID, RuleVersion: ruleVersion, CandidateCount: len(events),
		GroupsFormed: map[Level]int{}, SkippedPartitions: result.SkippedPartitions,
	}
	for _, g := range result.Groups {
		rep.GroupsFormed[g.Level]++
	}

	if err := persistGroups(ctx, pool, result.Groups, runID, ruleVersion, actor, now); err != nil {
		return rep, err
	}
	newlyPending, err := persistPending(ctx, pool, result.Pending, runID, ruleVersion, actor, now)
	if err != nil {
		return rep, err
	}
	rep.NewlyPending = newlyPending
	newlyUnresolved, err := persistUnresolved(ctx, pool, result.Unresolved, runID, ruleVersion, actor, now)
	if err != nil {
		return rep, err
	}
	rep.NewlyUnresolved = newlyUnresolved
	traceWritten, err := persistTrace(ctx, pool, result.Trace, runID, now)
	if err != nil {
		return rep, err
	}
	rep.TraceWritten = traceWritten

	proposalsWritten, err := persistProposals(ctx, pool, result.Proposals, runID, ruleVersion, now)
	if err != nil {
		return rep, err
	}
	rep.ProposalsWritten = proposalsWritten

	assertion, err := snapshotControlTotals(ctx, pool, runID, now)
	if err != nil {
		return rep, err
	}
	rep.Assertion = assertion

	if _, err := pool.Exec(ctx, `
		UPDATE recon_run SET finished_at = $2, groups_formed = $3, pending_count = $4, unresolved_count = $5
		WHERE run_id = $1`,
		runID, now, len(result.Groups), rep.NewlyPending, rep.NewlyUnresolved); err != nil {
		return rep, fmt.Errorf("match: closing run: %w", err)
	}

	if !assertion.OK() {
		return rep, fmt.Errorf("match: control equation failed to balance — %s", assertion.FirstFailure())
	}
	return rep, nil
}

// fetchCandidates reads every canonical event not in recon_state 'matched',
// ordered by business_date, source_system, source_record_id — the exact
// ordering the build plan names as the only sanctioned source of ordering
// for anything that decides a financial outcome.
func fetchCandidates(ctx context.Context, pool *pgxpool.Pool) ([]canonical.Event, error) {
	rows, err := pool.Query(ctx, `
		SELECT canonical_id, source_record_id, coalesce(business_event_id,''),
		       partner_code, source_system, event_type, business_date, event_time,
		       amount::text, currency, source_status, canonical_status,
		       coalesce(external_ref,''), coalesce(counterparty_ref,''), coalesce(reversal_ref,''),
		       coalesce(partner_loan_ref,''), coalesce(customer_surrogate,''),
		       raw_location, payload_hash, batch_key
		FROM canonical_event
		WHERE recon_state != 'matched'
		ORDER BY business_date, source_system, source_record_id`)
	if err != nil {
		return nil, fmt.Errorf("match: reading candidates: %w", err)
	}
	defer rows.Close()

	var out []canonical.Event
	for rows.Next() {
		var e canonical.Event
		var date time.Time
		var amountText string
		if err := rows.Scan(&e.CanonicalID, &e.SourceRecordID, &e.BusinessEventID,
			&e.Partner, &e.Source, &e.EventType, &date, &e.EventTime,
			&amountText, &e.Currency, &e.SourceStatus, &e.CanonicalStatus,
			&e.ExternalRef, &e.CounterpartyRef, &e.ReversalRef,
			&e.PartnerLoanRef, &e.CustomerSurrogate,
			&e.RawLocation, &e.PayloadHash, &e.BatchKey); err != nil {
			return nil, err
		}
		e.BusinessDate = date.Format("2006-01-02")
		amount, err := money.ParseDecimal(amountText)
		if err != nil {
			return nil, fmt.Errorf("match: canonical event %s has an unreadable amount %q: %w", e.CanonicalID, amountText, err)
		}
		e.Amount = amount
		out = append(out, e)
	}
	return out, rows.Err()
}

func persistGroups(ctx context.Context, pool *pgxpool.Pool, groups []Group, runID, ruleVersion, actor string, now time.Time) error {
	for start := 0; start < len(groups); start += pageSize {
		end := start + pageSize
		if end > len(groups) {
			end = len(groups)
		}
		if err := persistGroupPage(ctx, pool, groups[start:end], runID, ruleVersion, actor, now); err != nil {
			return err
		}
	}
	return nil
}

func persistGroupPage(ctx context.Context, pool *pgxpool.Pool, groups []Group, runID, ruleVersion, actor string, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("match: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	for _, g := range groups {
		evidence, err := json.Marshal(g.Evidence)
		if err != nil {
			return fmt.Errorf("match: marshalling evidence for %s: %w", g.GroupID, err)
		}
		var businessEventID any
		if g.BusinessEventID != "" {
			businessEventID = g.BusinessEventID
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO match_group (match_group_id, level, business_event_id, evidence, rule_version, accepted_at, match_run_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (match_group_id) DO NOTHING`,
			g.GroupID, string(g.Level), businessEventID, evidence, ruleVersion, now, runID)
		if err != nil {
			return fmt.Errorf("match: writing group %s: %w", g.GroupID, err)
		}
		if tag.RowsAffected() == 0 {
			continue // already accepted by an earlier run — idempotent rerun
		}

		var transitioned []string
		for _, m := range g.Members {
			if _, err := tx.Exec(ctx, `
				INSERT INTO match_member (match_group_id, canonical_id, role) VALUES ($1,$2,$3)
				ON CONFLICT (match_group_id, canonical_id) DO NOTHING`,
				g.GroupID, m.CanonicalID, string(m.Role)); err != nil {
				return fmt.Errorf("match: writing member %s of %s: %w", m.CanonicalID, g.GroupID, err)
			}
			var got string
			err := tx.QueryRow(ctx, `
				UPDATE canonical_event SET recon_state = 'matched', expires_at = NULL
				WHERE canonical_id = $1 AND recon_state != 'matched'
				RETURNING canonical_id`, m.CanonicalID).Scan(&got)
			if err != nil && !errorsIsNoRows(err) {
				return fmt.Errorf("match: transitioning %s to matched: %w", m.CanonicalID, err)
			}
			if got != "" {
				transitioned = append(transitioned, got)
			}
		}

		for _, canonicalID := range transitioned {
			if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
				OccurredAt: now, Actor: actor, Action: "match.accepted",
				SubjectType: "canonical_event", SubjectID: canonicalID,
				RuleVersion: ruleVersion, RunID: runID,
				After:  map[string]any{"recon_state": "matched", "match_group_id": g.GroupID, "level": string(g.Level)},
				Reason: fmt.Sprintf("accepted into %s match group %s", g.Level, g.GroupID),
			}); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func persistPending(ctx context.Context, pool *pgxpool.Pool, states []PendingState, runID, ruleVersion, actor string, now time.Time) (int, error) {
	total := 0
	for start := 0; start < len(states); start += pageSize {
		end := start + pageSize
		if end > len(states) {
			end = len(states)
		}
		n, err := persistPendingPage(ctx, pool, states[start:end], runID, ruleVersion, actor, now)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func persistPendingPage(ctx context.Context, pool *pgxpool.Pool, states []PendingState, runID, ruleVersion, actor string, now time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("match: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	n := 0
	for _, p := range states {
		var got string
		err := tx.QueryRow(ctx, `
			UPDATE canonical_event SET recon_state = 'pending', expires_at = $2
			WHERE canonical_id = $1 AND (recon_state != 'pending' OR expires_at IS DISTINCT FROM $2)
			RETURNING canonical_id`, p.CanonicalID, p.ExpiresAt).Scan(&got)
		if err != nil && !errorsIsNoRows(err) {
			return n, fmt.Errorf("match: transitioning %s to pending: %w", p.CanonicalID, err)
		}
		if got == "" {
			continue
		}
		n++
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actor, Action: "match.pending",
			SubjectType: "canonical_event", SubjectID: got,
			RuleVersion: ruleVersion, RunID: runID,
			After:  map[string]any{"recon_state": "pending", "expires_at": p.ExpiresAt.UTC().Format(time.RFC3339Nano)},
			Reason: "no accepted match yet; inside the grace window",
		}); err != nil {
			return n, err
		}
	}
	return n, tx.Commit(ctx)
}

func persistUnresolved(ctx context.Context, pool *pgxpool.Pool, states []UnresolvedState, runID, ruleVersion, actor string, now time.Time) (int, error) {
	total := 0
	for start := 0; start < len(states); start += pageSize {
		end := start + pageSize
		if end > len(states) {
			end = len(states)
		}
		n, err := persistUnresolvedPage(ctx, pool, states[start:end], runID, ruleVersion, actor, now)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

func persistUnresolvedPage(ctx context.Context, pool *pgxpool.Pool, states []UnresolvedState, runID, ruleVersion, actor string, now time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("match: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	n := 0
	for _, u := range states {
		var got string
		err := tx.QueryRow(ctx, `
			UPDATE canonical_event SET recon_state = 'unresolved', expires_at = NULL
			WHERE canonical_id = $1 AND recon_state != 'unresolved'
			RETURNING canonical_id`, u.CanonicalID).Scan(&got)
		if err != nil && !errorsIsNoRows(err) {
			return n, fmt.Errorf("match: transitioning %s to unresolved: %w", u.CanonicalID, err)
		}
		if got == "" {
			continue
		}
		n++
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actor, Action: "match.unresolved",
			SubjectType: "canonical_event", SubjectID: got,
			RuleVersion: ruleVersion, RunID: runID,
			After:  map[string]any{"recon_state": "unresolved"},
			Reason: "no accepted match at any level, and the grace window has elapsed",
		}); err != nil {
			return n, err
		}
	}
	return n, tx.Commit(ctx)
}

// persistTrace writes each trace entry not already present with the same
// decision and detail for that subject and level — a rerun of an unchanged
// state writes nothing new, but a genuinely different explanation (a
// recomputed expiry, a changed candidate set) is appended as new history
// rather than overwriting the old row.
func persistTrace(ctx context.Context, pool *pgxpool.Pool, entries []TraceEntry, runID string, now time.Time) (int, error) {
	written := 0
	for start := 0; start < len(entries); start += pageSize {
		end := start + pageSize
		if end > len(entries) {
			end = len(entries)
		}
		n, err := persistTracePage(ctx, pool, entries[start:end], runID, now)
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

func persistTracePage(ctx context.Context, pool *pgxpool.Pool, entries []TraceEntry, runID string, now time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("match: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	n := 0
	for _, e := range entries {
		var existingDetail string
		err := tx.QueryRow(ctx, `
			SELECT detail FROM match_trace
			WHERE subject_type = $1 AND subject_id = $2 AND level = $3 AND decision = $4
			ORDER BY trace_id DESC LIMIT 1`,
			string(e.SubjectType), e.SubjectID, string(e.Level), string(e.Decision)).Scan(&existingDetail)
		if err == nil && existingDetail == e.Detail {
			continue // unchanged since the last time this was evaluated
		}
		evidence, err := json.Marshal(e.Evidence)
		if err != nil {
			return n, fmt.Errorf("match: marshalling trace evidence for %s: %w", e.SubjectID, err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO match_trace (subject_type, subject_id, level, decision, detail, evidence, recorded_at, match_run_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			string(e.SubjectType), e.SubjectID, string(e.Level), string(e.Decision), e.Detail, evidence, now, runID); err != nil {
			return n, fmt.Errorf("match: writing trace for %s: %w", e.SubjectID, err)
		}
		n++
	}
	return n, tx.Commit(ctx)
}

func errorsIsNoRows(err error) bool {
	return err != nil && err.Error() == "no rows in result set"
}

// RunID names a reconciliation run by the simulated instant it ran at and the
// rules it ran under.
func RunID(now time.Time, ruleVersion string) string {
	return "recon-" + now.UTC().Format("20060102T150405Z") + "-" + short(ruleVersion)
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
