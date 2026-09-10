package match

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/money"
)

// BatchAssertion is the control equation's result for one batch:
//
//	accepted = matched + pending + unresolved
//
// evaluated in both count and INR. unaccounted must be exactly zero for the
// batch to pass. Reversals are surfaced as their own term (D10) — a subset of
// matched, shown separately rather than folded invisibly into it.
type BatchAssertion struct {
	BatchKey    string
	Accepted    int
	AcceptedINR money.Amount

	Quarantined int

	Matched       int
	MatchedINR    money.Amount
	Pending       int
	PendingINR    money.Amount
	Unresolved    int
	UnresolvedINR money.Amount

	ReversalCount int
	ReversalINR   money.Amount

	UnaccountedCount int
	UnaccountedINR   money.Amount
}

func (b BatchAssertion) ok() bool {
	return b.UnaccountedCount == 0 && b.UnaccountedINR.IsZero()
}

// AssertionResult is the control equation's result across every batch a run
// touched.
type AssertionResult struct {
	Batches []BatchAssertion
}

// OK reports whether every batch balanced exactly.
func (a AssertionResult) OK() bool {
	for _, b := range a.Batches {
		if !b.ok() {
			return false
		}
	}
	return true
}

// FirstFailure names the first offending batch and its exact delta — a loud
// failure that says where to look, not a bare boolean.
func (a AssertionResult) FirstFailure() string {
	for _, b := range a.Batches {
		if !b.ok() {
			return fmt.Sprintf("batch %s: accepted %d (%s) != matched %d (%s) + pending %d (%s) + unresolved %d (%s); unaccounted %d (%s)",
				b.BatchKey, b.Accepted, b.AcceptedINR,
				b.Matched, b.MatchedINR, b.Pending, b.PendingINR, b.Unresolved, b.UnresolvedINR,
				b.UnaccountedCount, b.UnaccountedINR)
		}
	}
	return ""
}

func (a AssertionResult) String() string {
	var s strings.Builder
	fmt.Fprintf(&s, "  control equation  accepted = matched + pending + unresolved, per batch\n")
	balanced := 0
	for _, b := range a.Batches {
		mark := "OK  "
		if !b.ok() {
			mark = "FAIL"
		} else {
			balanced++
		}
		fmt.Fprintf(&s, "    [%s] %-40s accepted=%d matched=%d pending=%d unresolved=%d reversals=%d(%s) unaccounted=%d(%s)\n",
			mark, b.BatchKey, b.Accepted, b.Matched, b.Pending, b.Unresolved, b.ReversalCount, b.ReversalINR,
			b.UnaccountedCount, b.UnaccountedINR)
	}
	fmt.Fprintf(&s, "  %d/%d batches balanced exactly\n", balanced, len(a.Batches))
	return s.String()
}

// snapshotControlTotals folds canonical_event.recon_state over every batch
// that has at least one canonical event, writes the snapshot, and returns the
// assertion result. This is the assertion layer of the three-layer control
// total design: structural (the recon_state CHECK and one_accepted_match_per_event
// constraints already make a double-match or an invalid state impossible to
// write), assertion (this function, a loud post-run equation), and ledger
// fold (`ctl verify full`, which recomputes independently from audit_log).
func snapshotControlTotals(ctx context.Context, pool *pgxpool.Pool, runID string, now time.Time) (AssertionResult, error) {
	rows, err := pool.Query(ctx, `
		SELECT sb.batch_key, sb.accepted_count, sb.accepted_total::text, sb.quarantined_count,
		       coalesce(f.matched, 0), coalesce(f.matched_total, '0')::text,
		       coalesce(f.pending, 0), coalesce(f.pending_total, '0')::text,
		       coalesce(f.unresolved, 0), coalesce(f.unresolved_total, '0')::text,
		       coalesce(f.reversals, 0), coalesce(f.reversal_total, '0')::text
		FROM source_batch sb
		LEFT JOIN (
			SELECT batch_key,
			       count(*) FILTER (WHERE recon_state = 'matched')    AS matched,
			       sum(amount) FILTER (WHERE recon_state = 'matched')    AS matched_total,
			       count(*) FILTER (WHERE recon_state = 'pending')    AS pending,
			       sum(amount) FILTER (WHERE recon_state = 'pending')    AS pending_total,
			       count(*) FILTER (WHERE recon_state = 'unresolved') AS unresolved,
			       sum(amount) FILTER (WHERE recon_state = 'unresolved') AS unresolved_total,
			       count(*) FILTER (WHERE recon_state = 'matched' AND canonical_status = 'REVERSED') AS reversals,
			       sum(amount) FILTER (WHERE recon_state = 'matched' AND canonical_status = 'REVERSED') AS reversal_total
			FROM canonical_event
			GROUP BY batch_key
		) f ON f.batch_key = sb.batch_key
		WHERE sb.sealed
		ORDER BY sb.batch_key`)
	if err != nil {
		return AssertionResult{}, fmt.Errorf("match: reading batches for control totals: %w", err)
	}
	defer rows.Close()

	var result AssertionResult
	for rows.Next() {
		var b BatchAssertion
		var acceptedINR, matchedINR, pendingINR, unresolvedINR, reversalINR string
		if err := rows.Scan(&b.BatchKey, &b.Accepted, &acceptedINR, &b.Quarantined,
			&b.Matched, &matchedINR, &b.Pending, &pendingINR, &b.Unresolved, &unresolvedINR,
			&b.ReversalCount, &reversalINR); err != nil {
			return AssertionResult{}, err
		}
		var err error
		if b.AcceptedINR, err = money.ParseDecimal(acceptedINR); err != nil {
			return AssertionResult{}, fmt.Errorf("match: batch %s accepted total: %w", b.BatchKey, err)
		}
		if b.MatchedINR, err = money.ParseDecimal(matchedINR); err != nil {
			return AssertionResult{}, fmt.Errorf("match: batch %s matched total: %w", b.BatchKey, err)
		}
		if b.PendingINR, err = money.ParseDecimal(pendingINR); err != nil {
			return AssertionResult{}, fmt.Errorf("match: batch %s pending total: %w", b.BatchKey, err)
		}
		if b.UnresolvedINR, err = money.ParseDecimal(unresolvedINR); err != nil {
			return AssertionResult{}, fmt.Errorf("match: batch %s unresolved total: %w", b.BatchKey, err)
		}
		if b.ReversalINR, err = money.ParseDecimal(reversalINR); err != nil {
			return AssertionResult{}, fmt.Errorf("match: batch %s reversal total: %w", b.BatchKey, err)
		}

		b.UnaccountedCount = b.Accepted - (b.Matched + b.Pending + b.Unresolved)
		b.UnaccountedINR = b.AcceptedINR.Sub(b.MatchedINR.Add(b.PendingINR).Add(b.UnresolvedINR))
		result.Batches = append(result.Batches, b)
	}
	if err := rows.Err(); err != nil {
		return AssertionResult{}, err
	}
	sort.Slice(result.Batches, func(i, j int) bool { return result.Batches[i].BatchKey < result.Batches[j].BatchKey })

	if err := writeSnapshots(ctx, pool, result, runID, now); err != nil {
		return result, err
	}
	return result, nil
}

func writeSnapshots(ctx context.Context, pool *pgxpool.Pool, result AssertionResult, runID string, now time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("match: begin snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	for _, b := range result.Batches {
		if _, err := tx.Exec(ctx, `
			INSERT INTO control_total_snapshot
				(batch_key, match_run_id, accepted_count, accepted_total, quarantined_count,
				 matched_count, matched_total, pending_count, pending_total, unresolved_count, unresolved_total,
				 reversal_count, reversal_total, unaccounted_count, unaccounted_total, snapshotted_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
			ON CONFLICT (batch_key, match_run_id) DO NOTHING`,
			b.BatchKey, runID, b.Accepted, b.AcceptedINR.String(), b.Quarantined,
			b.Matched, b.MatchedINR.String(), b.Pending, b.PendingINR.String(), b.Unresolved, b.UnresolvedINR.String(),
			b.ReversalCount, b.ReversalINR.String(), b.UnaccountedCount, b.UnaccountedINR.String(), now); err != nil {
			return fmt.Errorf("match: writing snapshot for %s: %w", b.BatchKey, err)
		}
	}
	return tx.Commit(ctx)
}
