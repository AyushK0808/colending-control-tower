// Package exception implements the brief §7 exception record, ownership
// routing, the close-or-hold decision, and segregation of duties over
// overrides.
//
// An exception is generated only from facts already sitting in the database
// — an unresolved canonical event (M5's recon_state), an ingestion finding
// (duplicate business event, control-total mismatch), or an unmapped source
// status — never invented, and never a second source of truth for anything
// M4/M5 already decided. Sync is idempotent by construction: exception_id is
// derived from the classification and the affected subject, the same shape
// as canonical_id and match_group_id, so re-running it after nothing has
// changed writes nothing new.
//
// Status and override history are not columns here. They are audit_log rows
// carrying subject_type = 'exception' — the one ledger every other state
// transition in this system is recorded in. A second, competing history
// table would only invite the two to disagree.
package exception

import (
	"crypto/sha256"
	"encoding/base32"
	"strings"
	"time"

	"colending/internal/money"
)

// Classification is the closed vocabulary an exception is filed under. It
// mirrors brief §7's ownership table exactly, plus one bucket —
// unresolved_unclassified — for an event that is genuinely unresolved but
// whose cause the deterministic engine has no stronger evidence for than "no
// accepted match arrived in time".
type Classification string

const (
	ClassMissingOrMalformed     Classification = "missing_or_malformed_partner_event"
	ClassDuplicateBusinessEvent Classification = "duplicate_business_event"
	ClassAmountMismatch         Classification = "amount_or_allocation_mismatch"
	ClassStatusMismatch         Classification = "status_mismatch"
	ClassOrphanReversal         Classification = "orphan_reversal"
	ClassSchemaBreach           Classification = "schema_or_contract_breach"
	ClassControlTotalMismatch   Classification = "control_total_mismatch"
	ClassUnresolvedUnclassified Classification = "unresolved_unclassified"
)

// Classifications lists every value in the closed vocabulary, in the order
// brief §7's ownership table states them.
func Classifications() []Classification {
	return []Classification{
		ClassMissingOrMalformed, ClassDuplicateBusinessEvent, ClassAmountMismatch,
		ClassStatusMismatch, ClassOrphanReversal, ClassSchemaBreach,
		ClassControlTotalMismatch, ClassUnresolvedUnclassified,
	}
}

// CauseConfidence labels how strongly the recorded cause is known.
// Confirmed means the cause is a database fact — an arithmetic control-total
// break, a duplicate business-event key, a status literally absent from the
// active ruleset's status_map. Everything else is Inferred, even when the
// engine is confident: "no corroborating record arrived by cut-off plus
// grace" is evidence of absence, not proof of a root cause, and over-claiming
// Confirmed here is exactly the shortcut the brief asks not to take.
type CauseConfidence string

const (
	CauseConfirmed CauseConfidence = "confirmed"
	CauseInferred  CauseConfidence = "inferred"
)

// Priority is the queue ranking. Phase 1 keeps this to a simple value-banded
// model; brief §7's configurable, multi-factor priority model is Phase 2
// (M13) scope and is not claimed here.
type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityMedium Priority = "medium"
	PriorityHigh   Priority = "high"
)

// Status is the exception's lifecycle state.
type Status string

const (
	StatusOpen            Status = "open"
	StatusOwned           Status = "owned"
	StatusPendingApproval Status = "pending_approval"
	StatusOverridden      Status = "overridden"
	StatusResolved        Status = "resolved"
)

// MemberType names what an exception_member row points at.
type MemberType string

const (
	MemberCanonicalEvent MemberType = "canonical_event"
	MemberSourceRecord   MemberType = "source_record"
	MemberBatch          MemberType = "batch"
)

// Exception is brief §7's minimum exception record in full: unique ID and
// classification; affected source records/business event/partner/INR value;
// detected time, age, priority, and the SLA clock; evidence and the
// rule/model that produced the classification; likely cause labelled
// confirmed or inferred; owner, recommended next action, and escalation
// path; status. Comments/attachments live in exception_comment, and override
// history is read from audit_log — see ListHistory.
type Exception struct {
	ExceptionID     string
	Classification  Classification
	BusinessEventID string
	PartnerCode     string
	Amount          money.Amount
	Currency        string
	BusinessDate    string

	DetectedAt time.Time
	Priority   Priority
	SLADueAt   time.Time

	Evidence    map[string]any
	RuleOrModel string
	RuleVersion string

	Cause           string
	CauseConfidence CauseConfidence

	Owner          string
	NextAction     string
	EscalationPath string

	Status      Status
	OwnedBy     string
	Overridable bool

	CreatedRunID string
	CreatedAt    time.Time
	UpdatedAt    time.Time

	Members []Member
}

// Age is brief §7's "age" field: how long an exception has been outstanding
// as of the simulated clock the caller supplies. It is a function, never a
// stored column, because a stored age would go stale the instant the clock
// moves and nobody re-wrote every row.
func (e Exception) Age(now time.Time) time.Duration { return now.Sub(e.DetectedAt) }

// Overdue reports whether the exception has passed its SLA clock.
func (e Exception) Overdue(now time.Time) bool { return now.After(e.SLADueAt) }

// Member is one affected source record, canonical event, or batch.
type Member struct {
	Type MemberType
	ID   string
}

// Comment is one entry in an exception's comments/attachments/evidence-
// references trail (brief §7).
type Comment struct {
	CommentID     int64
	ExceptionID   string
	Actor         string
	Body          string
	AttachmentRef string
	CreatedAt     time.Time
}

func priorityFor(amount money.Amount) Priority {
	high, _ := money.ParseDecimal("500000.00")
	medium, _ := money.ParseDecimal("50000.00")
	abs := absAmount(amount)
	switch {
	case abs.Cmp(high) >= 0:
		return PriorityHigh
	case abs.Cmp(medium) >= 0:
		return PriorityMedium
	default:
		return PriorityLow
	}
}

// exceptionID derives a stable identifier from what the exception says and
// about which subject — never allocated — so re-syncing an unchanged
// unresolved set is a complete no-op, the same idempotency shape as
// canonical_id and match_group_id.
func exceptionID(class Classification, subject string) string {
	return hash20(string(class) + "|" + subject)
}

func hash20(s string) string {
	sum := sha256.Sum256([]byte(s))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return strings.ToLower(enc[:20])
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func absAmount(a money.Amount) money.Amount {
	if a.Cmp(money.Zero) < 0 {
		return a.Neg()
	}
	return a
}

// runID names a sync run by the simulated instant it ran at.
func runID(prefix string, now time.Time) string {
	return prefix + "-" + now.UTC().Format("20060102T150405Z")
}

// SyncRunID names a Sync run by the simulated instant it ran at — computable
// before calling Sync, so a caller can attach it to a scoped logger for
// every line the run produces.
func SyncRunID(now time.Time) string { return runID("exsync", now) }
