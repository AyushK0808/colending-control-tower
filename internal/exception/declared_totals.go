package exception

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/money"
)

// declaredTotalBreak is a batch whose partner-declared control total does
// not agree with what was received — brief §4's control_total_mismatch
// anomaly class, detected at ingestion (M3) and recorded on source_batch.
//
// Found by the M14 cold run: until then Sync raised the
// control_total_mismatch class only from the post-run control-*equation*
// snapshot, which balances by construction, so the one class the ownership
// table marks non-overridable was never raised for the case the brief
// describes. See docs/DECISION-LOG.md, "M14 honesty pass".
type declaredTotalBreak struct {
	BatchKey      string
	PartnerCode   string
	SourceSystem  string
	BusinessDate  string
	ReceivedCount int
	ReceivedTotal money.Amount
	DeclaredCount *int
	DeclaredTotal *money.Amount
}

func declaredTotalBreaks(ctx context.Context, pool *pgxpool.Pool) ([]declaredTotalBreak, error) {
	rows, err := pool.Query(ctx, `
		SELECT batch_key, partner_code, source_system, coalesce(business_date, current_date),
		       received_count, received_total::text, declared_count, declared_total::text
		FROM source_batch
		WHERE control_total_assertable AND control_total_ok = false
		ORDER BY batch_key`)
	if err != nil {
		return nil, fmt.Errorf("exception: reading declared control-total breaks: %w", err)
	}
	defer rows.Close()

	var out []declaredTotalBreak
	for rows.Next() {
		var b declaredTotalBreak
		var date time.Time
		var receivedTotal string
		var declaredTotal *string
		if err := rows.Scan(&b.BatchKey, &b.PartnerCode, &b.SourceSystem, &date,
			&b.ReceivedCount, &receivedTotal, &b.DeclaredCount, &declaredTotal); err != nil {
			return nil, err
		}
		b.BusinessDate = date.Format("2006-01-02")
		amt, err := money.ParseDecimal(receivedTotal)
		if err != nil {
			return nil, fmt.Errorf("exception: batch %s has an unreadable received total %q: %w", b.BatchKey, receivedTotal, err)
		}
		b.ReceivedTotal = amt
		if declaredTotal != nil {
			d, err := money.ParseDecimal(*declaredTotal)
			if err != nil {
				return nil, fmt.Errorf("exception: batch %s has an unreadable declared total %q: %w", b.BatchKey, *declaredTotal, err)
			}
			b.DeclaredTotal = &d
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// openDeclaredTotalException files one control_total_mismatch exception per
// mis-declared batch. The subject is "declared|<batch_key>", distinct from
// the control-equation break's "<batch_key>", so a batch that somehow failed
// both would carry both facts rather than one hiding the other. The amount
// is the absolute difference between declared and received totals — the
// value a person has to explain before the batch can be attested.
func openDeclaredTotalException(ctx context.Context, pool *pgxpool.Pool, b declaredTotalBreak, entry OwnershipEntry,
	ruleVersion, actor, syncRunID string, now time.Time) (bool, error) {

	id := exceptionID(ClassControlTotalMismatch, "declared|"+b.BatchKey)

	var delta money.Amount
	declaredTotal, declaredCount := "(absent)", "(absent)"
	if b.DeclaredTotal != nil {
		delta = absAmount(b.DeclaredTotal.Sub(b.ReceivedTotal))
		declaredTotal = b.DeclaredTotal.String()
	}
	if b.DeclaredCount != nil {
		declaredCount = fmt.Sprint(*b.DeclaredCount)
	}
	evidence, err := json.Marshal(map[string]any{
		"batch_key":      b.BatchKey,
		"source_system":  b.SourceSystem,
		"declared_count": declaredCount,
		"declared_total": declaredTotal,
		"received_count": b.ReceivedCount,
		"received_total": b.ReceivedTotal.String(),
		"difference":     delta.String(),
		"check":          "declared control total vs sum of received records (ingestion, M3)",
	})
	if err != nil {
		return false, fmt.Errorf("exception: marshalling evidence for %s: %w", id, err)
	}
	cause := fmt.Sprintf(
		"batch %s: the partner declared %s record(s) totalling %s but sent %d totalling %s (difference %s); the batch cannot be attested until the declaration is explained",
		b.BatchKey, declaredCount, declaredTotal, b.ReceivedCount, b.ReceivedTotal, delta)

	return insertException(ctx, pool, insertParams{
		ExceptionID:     id,
		Classification:  ClassControlTotalMismatch,
		PartnerCode:     b.PartnerCode,
		Amount:          delta,
		Currency:        "INR",
		BusinessDate:    b.BusinessDate,
		DetectedAt:      now,
		Priority:        PriorityHigh,
		SLADueAt:        now.Add(time.Duration(entry.SLAHours) * time.Hour),
		Evidence:        evidence,
		RuleOrModel:     "ingest.controltotal (M3 declared-vs-received check)",
		RuleVersion:     ruleVersion,
		Cause:           cause,
		CauseConfidence: CauseConfirmed,
		Owner:           entry.Owner,
		NextAction:      entry.NextAction,
		EscalationPath:  entry.EscalationPath,
		Overridable:     entry.Overridable,
		CreatedRunID:    syncRunID,
		Members:         []Member{{Type: MemberBatch, ID: b.BatchKey}},
	}, actor, now)
}
