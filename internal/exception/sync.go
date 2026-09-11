package exception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/money"
)

// Report is what one Sync run did.
type Report struct {
	RunID        string
	EventsSeen   int
	Opened       int
	AlreadyOpen  int
	ControlTotal int
}

// Sync opens an exception for every unresolved canonical event and every
// unbalanced batch that does not already have one.
//
// It reads three existing facts, never inventing a new decision:
//
//   - canonical_event.recon_state = 'unresolved' — M5's authoritative state;
//   - ingest_finding — duplicate business events M3 already recorded;
//   - source_batch — declared-vs-received control-total breaks M3 already
//     recorded (control_total_assertable AND NOT control_total_ok);
//   - control_total_snapshot — M5's post-run control-equation assertion,
//     per batch.
//
// exception_id is derived from the classification and the affected subject,
// so a rerun over an unchanged unresolved set opens nothing new — the same
// idempotency shape as canonical_id and match_group_id.
func Sync(ctx context.Context, pool *pgxpool.Pool, ownership OwnershipTable, ruleVersion, actor string, now time.Time) (Report, error) {
	if actor == "" {
		return Report{}, errors.New("exception: actor is required — the audit chain records who synced the queue")
	}
	rep := Report{RunID: SyncRunID(now)}

	dup, err := duplicateBusinessEvents(ctx, pool)
	if err != nil {
		return rep, err
	}

	events, err := unresolvedEvents(ctx, pool)
	if err != nil {
		return rep, err
	}
	rep.EventsSeen = len(events)

	for _, e := range events {
		class, cause, confidence := classifyEvent(e, dup)
		entry, ok := ownership.For(class)
		if !ok {
			return rep, fmt.Errorf("exception: no ownership entry for classification %q", class)
		}
		opened, err := openEventException(ctx, pool, e, class, cause, confidence, entry, ruleVersion, actor, rep.RunID, now)
		if err != nil {
			return rep, err
		}
		if opened {
			rep.Opened++
		} else {
			rep.AlreadyOpen++
		}
	}

	breaks, err := controlTotalBreaks(ctx, pool)
	if err != nil {
		return rep, err
	}
	entry, ok := ownership.For(ClassControlTotalMismatch)
	if !ok {
		return rep, fmt.Errorf("exception: no ownership entry for classification %q", ClassControlTotalMismatch)
	}
	for _, b := range breaks {
		opened, err := openControlTotalException(ctx, pool, b, entry, ruleVersion, actor, rep.RunID, now)
		if err != nil {
			return rep, err
		}
		if opened {
			rep.Opened++
			rep.ControlTotal++
		} else {
			rep.AlreadyOpen++
		}
	}

	// Declared-vs-received control-total breaks recorded at ingestion — the
	// case brief §4's control_total_mismatch class actually describes.
	// Added after the M14 cold run found this class was never raised for it.
	declared, err := declaredTotalBreaks(ctx, pool)
	if err != nil {
		return rep, err
	}
	for _, b := range declared {
		opened, err := openDeclaredTotalException(ctx, pool, b, entry, ruleVersion, actor, rep.RunID, now)
		if err != nil {
			return rep, err
		}
		if opened {
			rep.Opened++
			rep.ControlTotal++
		} else {
			rep.AlreadyOpen++
		}
	}

	return rep, nil
}

// unresolvedEvent is the slice of canonical_event this package needs to
// classify and file an exception for.
type unresolvedEvent struct {
	CanonicalID     string
	BusinessEventID string
	PartnerCode     string
	SourceSystem    string
	BusinessDate    string
	EventTime       time.Time
	Amount          money.Amount
	Currency        string
	SourceStatus    string
	CanonicalStatus string
	RawLocation     string
}

func unresolvedEvents(ctx context.Context, pool *pgxpool.Pool) ([]unresolvedEvent, error) {
	rows, err := pool.Query(ctx, `
		SELECT canonical_id, coalesce(business_event_id,''), partner_code, source_system,
		       business_date, event_time, amount::text, currency, source_status, canonical_status, raw_location
		FROM canonical_event
		WHERE recon_state = 'unresolved'
		ORDER BY canonical_id`)
	if err != nil {
		return nil, fmt.Errorf("exception: reading unresolved canonical events: %w", err)
	}
	defer rows.Close()

	var out []unresolvedEvent
	for rows.Next() {
		var e unresolvedEvent
		var date time.Time
		var amountText string
		if err := rows.Scan(&e.CanonicalID, &e.BusinessEventID, &e.PartnerCode, &e.SourceSystem,
			&date, &e.EventTime, &amountText, &e.Currency, &e.SourceStatus, &e.CanonicalStatus, &e.RawLocation); err != nil {
			return nil, err
		}
		e.BusinessDate = date.Format("2006-01-02")
		amt, err := money.ParseDecimal(amountText)
		if err != nil {
			return nil, fmt.Errorf("exception: canonical event %s has an unreadable amount %q: %w", e.CanonicalID, amountText, err)
		}
		e.Amount = amt
		out = append(out, e)
	}
	return out, rows.Err()
}

// duplicateBusinessEvents returns the set of (partner, source, business
// event) keys M3's ingestion recorded as submitted more than once.
func duplicateBusinessEvents(ctx context.Context, pool *pgxpool.Pool) (map[string]bool, error) {
	rows, err := pool.Query(ctx, `
		SELECT partner_code, source_system, subject_id FROM ingest_finding WHERE code = 'DUPLICATE_BUSINESS_EVENT'`)
	if err != nil {
		return nil, fmt.Errorf("exception: reading duplicate-event findings: %w", err)
	}
	defer rows.Close()

	set := map[string]bool{}
	for rows.Next() {
		var partner, source, subject string
		if err := rows.Scan(&partner, &source, &subject); err != nil {
			return nil, err
		}
		set[partner+"|"+source+"|"+subject] = true
	}
	return set, rows.Err()
}

// classifyEvent assigns a classification honestly: confirmed only where the
// cause is a database fact, inferred everywhere else.
func classifyEvent(e unresolvedEvent, dup map[string]bool) (Classification, string, CauseConfidence) {
	if e.BusinessEventID != "" && dup[e.PartnerCode+"|"+e.SourceSystem+"|"+e.BusinessEventID] {
		return ClassDuplicateBusinessEvent,
			fmt.Sprintf("business event %s was submitted more than once by %s in the %s feed (ingest_finding DUPLICATE_BUSINESS_EVENT)",
				e.BusinessEventID, e.PartnerCode, e.SourceSystem),
			CauseConfirmed
	}
	if e.CanonicalStatus == "UNKNOWN" {
		return ClassSchemaBreach,
			fmt.Sprintf("source status %q has no entry in the active ruleset's canonical.status_map for source %q",
				e.SourceStatus, e.SourceSystem),
			CauseConfirmed
	}
	if e.BusinessEventID == "" {
		return ClassMissingOrMalformed,
			"the record carries no verifiable business event identity after normalisation, so it cannot be corroborated against another source",
			CauseConfirmed
	}
	return ClassUnresolvedUnclassified,
		"no accepted match at any level, and the grace window has elapsed; see match_trace for the levels evaluated and declined",
		CauseInferred
}

func openEventException(ctx context.Context, pool *pgxpool.Pool, e unresolvedEvent, class Classification,
	cause string, confidence CauseConfidence, entry OwnershipEntry, ruleVersion, actor, syncRunID string, now time.Time) (bool, error) {

	id := exceptionID(class, e.CanonicalID)
	evidence, err := json.Marshal(map[string]any{
		"canonical_id":      e.CanonicalID,
		"business_event_id": nullable(e.BusinessEventID),
		"partner_code":      e.PartnerCode,
		"source_system":     e.SourceSystem,
		"source_status":     e.SourceStatus,
		"canonical_status":  e.CanonicalStatus,
		"raw_location":      e.RawLocation,
	})
	if err != nil {
		return false, fmt.Errorf("exception: marshalling evidence for %s: %w", id, err)
	}

	slaDue := now.Add(time.Duration(entry.SLAHours) * time.Hour)
	priority := priorityFor(e.Amount)

	return insertException(ctx, pool, insertParams{
		ExceptionID:     id,
		Classification:  class,
		BusinessEventID: e.BusinessEventID,
		PartnerCode:     e.PartnerCode,
		Amount:          e.Amount,
		Currency:        e.Currency,
		BusinessDate:    e.BusinessDate,
		DetectedAt:      now,
		Priority:        priority,
		SLADueAt:        slaDue,
		Evidence:        evidence,
		RuleOrModel:     "match.unresolved (M5 deterministic reconciliation)",
		RuleVersion:     ruleVersion,
		Cause:           cause,
		CauseConfidence: confidence,
		Owner:           entry.Owner,
		NextAction:      entry.NextAction,
		EscalationPath:  entry.EscalationPath,
		Overridable:     entry.Overridable,
		CreatedRunID:    syncRunID,
		Members:         []Member{{Type: MemberCanonicalEvent, ID: e.CanonicalID}},
	}, actor, now)
}

// controlTotalBreak is one batch whose control equation did not balance on
// its most recent reconciliation run.
type controlTotalBreak struct {
	BatchKey         string
	PartnerCode      string
	BusinessDate     string
	UnaccountedCount int
	UnaccountedTotal money.Amount
	AcceptedCount    int
	MatchedCount     int
	PendingCount     int
	UnresolvedCount  int
}

func controlTotalBreaks(ctx context.Context, pool *pgxpool.Pool) ([]controlTotalBreak, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT ON (cts.batch_key)
		       cts.batch_key, sb.partner_code, coalesce(sb.business_date, current_date),
		       cts.unaccounted_count, cts.unaccounted_total::text,
		       cts.accepted_count, cts.matched_count, cts.pending_count, cts.unresolved_count
		FROM control_total_snapshot cts
		JOIN source_batch sb ON sb.batch_key = cts.batch_key
		ORDER BY cts.batch_key, cts.snapshotted_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("exception: reading control-total snapshots: %w", err)
	}
	defer rows.Close()

	var out []controlTotalBreak
	for rows.Next() {
		var b controlTotalBreak
		var date time.Time
		var unaccountedTotal string
		if err := rows.Scan(&b.BatchKey, &b.PartnerCode, &date, &b.UnaccountedCount, &unaccountedTotal,
			&b.AcceptedCount, &b.MatchedCount, &b.PendingCount, &b.UnresolvedCount); err != nil {
			return nil, err
		}
		b.BusinessDate = date.Format("2006-01-02")
		amt, err := money.ParseDecimal(unaccountedTotal)
		if err != nil {
			return nil, fmt.Errorf("exception: batch %s has an unreadable unaccounted total %q: %w", b.BatchKey, unaccountedTotal, err)
		}
		b.UnaccountedTotal = amt
		if b.UnaccountedCount == 0 && amt.IsZero() {
			continue // balanced; not a break
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func openControlTotalException(ctx context.Context, pool *pgxpool.Pool, b controlTotalBreak, entry OwnershipEntry,
	ruleVersion, actor, syncRunID string, now time.Time) (bool, error) {

	id := exceptionID(ClassControlTotalMismatch, b.BatchKey)
	evidence, err := json.Marshal(map[string]any{
		"batch_key":         b.BatchKey,
		"accepted_count":    b.AcceptedCount,
		"matched_count":     b.MatchedCount,
		"pending_count":     b.PendingCount,
		"unresolved_count":  b.UnresolvedCount,
		"unaccounted_count": b.UnaccountedCount,
		"unaccounted_total": b.UnaccountedTotal.String(),
		"equation":          "accepted = matched + pending + unresolved",
	})
	if err != nil {
		return false, fmt.Errorf("exception: marshalling evidence for %s: %w", id, err)
	}

	amount := absAmount(b.UnaccountedTotal)
	cause := fmt.Sprintf(
		"batch %s: accepted %d record(s) but matched+pending+unresolved = %d; the control equation does not balance (unaccounted %d record(s), %s)",
		b.BatchKey, b.AcceptedCount, b.AcceptedCount-b.UnaccountedCount, b.UnaccountedCount, b.UnaccountedTotal)

	return insertException(ctx, pool, insertParams{
		ExceptionID:     id,
		Classification:  ClassControlTotalMismatch,
		PartnerCode:     b.PartnerCode,
		Amount:          amount,
		Currency:        "INR",
		BusinessDate:    b.BusinessDate,
		DetectedAt:      now,
		Priority:        PriorityHigh,
		SLADueAt:        now.Add(time.Duration(entry.SLAHours) * time.Hour),
		Evidence:        evidence,
		RuleOrModel:     "match.controltotal (M5 control equation)",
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

type insertParams struct {
	ExceptionID     string
	Classification  Classification
	BusinessEventID string
	PartnerCode     string
	Amount          money.Amount
	Currency        string
	BusinessDate    string
	DetectedAt      time.Time
	Priority        Priority
	SLADueAt        time.Time
	Evidence        []byte
	RuleOrModel     string
	RuleVersion     string
	Cause           string
	CauseConfidence CauseConfidence
	Owner           string
	NextAction      string
	EscalationPath  string
	Overridable     bool
	CreatedRunID    string
	Members         []Member
}

// insertException writes the exception row, its members, and an audit entry
// in one transaction. ON CONFLICT DO NOTHING on exception_id is what makes a
// rerun over an unchanged unresolved set a true no-op.
func insertException(ctx context.Context, pool *pgxpool.Pool, p insertParams, actor string, now time.Time) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("exception: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO exception
			(exception_id, classification, business_event_id, partner_code, amount, currency, business_date,
			 detected_at, priority, sla_due_at, evidence, rule_or_model, rule_version,
			 cause, cause_confidence, owner, next_action, escalation_path, status, overridable,
			 created_run_id, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,'open',$19,$20,$21,$21)
		ON CONFLICT (exception_id) DO NOTHING`,
		p.ExceptionID, string(p.Classification), nullable(p.BusinessEventID), p.PartnerCode,
		p.Amount.String(), p.Currency, p.BusinessDate,
		p.DetectedAt, string(p.Priority), p.SLADueAt, p.Evidence, p.RuleOrModel, p.RuleVersion,
		p.Cause, string(p.CauseConfidence), p.Owner, p.NextAction, p.EscalationPath, p.Overridable,
		p.CreatedRunID, now)
	if err != nil {
		return false, fmt.Errorf("exception: writing %s: %w", p.ExceptionID, err)
	}
	if tag.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}

	for _, m := range p.Members {
		if _, err := tx.Exec(ctx, `
			INSERT INTO exception_member (exception_id, member_type, member_id) VALUES ($1,$2,$3)
			ON CONFLICT DO NOTHING`, p.ExceptionID, string(m.Type), m.ID); err != nil {
			return false, fmt.Errorf("exception: writing member %s for %s: %w", m.ID, p.ExceptionID, err)
		}
	}

	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: actor, Action: "exception.opened",
		SubjectType: "exception", SubjectID: p.ExceptionID,
		RuleVersion: p.RuleVersion, RunID: p.CreatedRunID,
		After: map[string]any{
			"classification":   string(p.Classification),
			"status":           "open",
			"amount":           p.Amount.String(),
			"cause_confidence": string(p.CauseConfidence),
			"owner":            p.Owner,
			"overridable":      p.Overridable,
		},
		Reason: p.Cause,
	}); err != nil {
		return false, err
	}

	return true, tx.Commit(ctx)
}
