package exception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/money"
)

const listColumns = `
	exception_id, classification, coalesce(business_event_id,''), partner_code, amount::text, currency, business_date,
	detected_at, priority, sla_due_at, evidence, rule_or_model, rule_version,
	cause, cause_confidence, owner, next_action, escalation_path, status, coalesce(owned_by,''), overridable,
	created_run_id, created_at, updated_at`

func scanException(row pgx.Row) (Exception, error) {
	var e Exception
	var (
		amountText, priority, classification, confidence, status string
		date                                                      time.Time
		evidence                                                  []byte
	)
	if err := row.Scan(
		&e.ExceptionID, &classification, &e.BusinessEventID, &e.PartnerCode, &amountText, &e.Currency, &date,
		&e.DetectedAt, &priority, &e.SLADueAt, &evidence, &e.RuleOrModel, &e.RuleVersion,
		&e.Cause, &confidence, &e.Owner, &e.NextAction, &e.EscalationPath, &status, &e.OwnedBy, &e.Overridable,
		&e.CreatedRunID, &e.CreatedAt, &e.UpdatedAt,
	); err != nil {
		return Exception{}, err
	}
	e.Classification = Classification(classification)
	e.Priority = Priority(priority)
	e.CauseConfidence = CauseConfidence(confidence)
	e.Status = Status(status)
	e.BusinessDate = date.Format("2006-01-02")
	amt, err := money.ParseDecimal(amountText)
	if err != nil {
		return Exception{}, fmt.Errorf("exception: %s has an unreadable amount %q: %w", e.ExceptionID, amountText, err)
	}
	e.Amount = amt
	if len(evidence) > 0 {
		if err := json.Unmarshal(evidence, &e.Evidence); err != nil {
			return Exception{}, fmt.Errorf("exception: %s has unreadable evidence: %w", e.ExceptionID, err)
		}
	}
	return e, nil
}

// Filter narrows List. A zero Filter lists everything.
type Filter struct {
	Status         Status
	Classification Classification
	BusinessDate   string
	Limit          int
}

// List returns exceptions matching filter, most recently detected first.
func List(ctx context.Context, pool *pgxpool.Pool, f Filter) ([]Exception, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 500
	}
	var businessDate any
	if f.BusinessDate != "" {
		businessDate = f.BusinessDate
	}
	rows, err := pool.Query(ctx, `
		SELECT `+listColumns+`
		FROM exception
		WHERE ($1 = '' OR status = $1)
		  AND ($2 = '' OR classification = $2)
		  AND ($3::date IS NULL OR business_date = $3::date)
		ORDER BY detected_at DESC, exception_id
		LIMIT $4`,
		string(f.Status), string(f.Classification), businessDate, limit)
	if err != nil {
		return nil, fmt.Errorf("exception: listing: %w", err)
	}
	defer rows.Close()

	var out []Exception
	for rows.Next() {
		e, err := scanException(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Get returns one exception with its members.
func Get(ctx context.Context, pool *pgxpool.Pool, exceptionID string) (Exception, error) {
	row := pool.QueryRow(ctx, `SELECT `+listColumns+` FROM exception WHERE exception_id = $1`, exceptionID)
	e, err := scanException(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Exception{}, ErrNotFound
	}
	if err != nil {
		return Exception{}, err
	}

	rows, err := pool.Query(ctx, `SELECT member_type, member_id FROM exception_member WHERE exception_id = $1 ORDER BY member_type, member_id`, exceptionID)
	if err != nil {
		return Exception{}, fmt.Errorf("exception: reading members of %s: %w", exceptionID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var m Member
		var t string
		if err := rows.Scan(&t, &m.ID); err != nil {
			return Exception{}, err
		}
		m.Type = MemberType(t)
		e.Members = append(e.Members, m)
	}
	return e, rows.Err()
}

// AddComment appends a comment (and, optionally, an evidence/attachment
// reference) to an exception's trail. Brief §7 requires this field; it is
// never optional in this package's write path.
func AddComment(ctx context.Context, pool *pgxpool.Pool, exceptionID, actor, body, attachmentRef string, now time.Time) (Comment, error) {
	if actor == "" || body == "" {
		return Comment{}, errors.New("exception: a comment requires both an actor and a body")
	}
	c := Comment{ExceptionID: exceptionID, Actor: actor, Body: body, AttachmentRef: attachmentRef, CreatedAt: now}
	err := pool.QueryRow(ctx, `
		INSERT INTO exception_comment (exception_id, actor, body, attachment_ref, created_at)
		VALUES ($1,$2,$3,$4,$5) RETURNING comment_id`,
		exceptionID, actor, body, nullable(attachmentRef), now).Scan(&c.CommentID)
	if err != nil {
		return Comment{}, fmt.Errorf("exception: adding comment to %s: %w", exceptionID, err)
	}
	return c, nil
}

// ListComments returns every comment on an exception, oldest first.
func ListComments(ctx context.Context, pool *pgxpool.Pool, exceptionID string) ([]Comment, error) {
	rows, err := pool.Query(ctx, `
		SELECT comment_id, exception_id, actor, body, coalesce(attachment_ref,''), created_at
		FROM exception_comment WHERE exception_id = $1 ORDER BY created_at, comment_id`, exceptionID)
	if err != nil {
		return nil, fmt.Errorf("exception: reading comments for %s: %w", exceptionID, err)
	}
	defer rows.Close()

	var out []Comment
	for rows.Next() {
		var c Comment
		if err := rows.Scan(&c.CommentID, &c.ExceptionID, &c.Actor, &c.Body, &c.AttachmentRef, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListHistory returns the complete status and override history for an
// exception: every audit_log row carrying subject_type = 'exception' and
// this exception's id, in chain order. This is brief §7's "complete status
// and override history" field — read from the one ledger every other
// transition in this system is recorded in, not a second, competing log.
func ListHistory(ctx context.Context, pool *pgxpool.Pool, exceptionID string) ([]audit.Record, error) {
	rows, err := pool.Query(ctx, `
		SELECT seq, occurred_at, actor, action, subject_type, subject_id,
		       coalesce(rule_version,''), coalesce(run_id,''),
		       before_state, after_state, coalesce(reason,''), prev_hash, hash
		FROM audit_log
		WHERE subject_type = 'exception' AND subject_id = $1
		ORDER BY seq`, exceptionID)
	if err != nil {
		return nil, fmt.Errorf("exception: reading history for %s: %w", exceptionID, err)
	}
	defer rows.Close()

	var out []audit.Record
	for rows.Next() {
		var r audit.Record
		var before, after []byte
		if err := rows.Scan(&r.Seq, &r.OccurredAt, &r.Actor, &r.Action, &r.SubjectType, &r.SubjectID,
			&r.RuleVersion, &r.RunID, &before, &after, &r.Reason, &r.PrevHash, &r.Hash); err != nil {
			return nil, err
		}
		if len(before) > 0 {
			_ = json.Unmarshal(before, &r.Before)
		}
		if len(after) > 0 {
			_ = json.Unmarshal(after, &r.After)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Claim assigns an exception to an operator, transitioning open -> owned.
func Claim(ctx context.Context, pool *pgxpool.Pool, exceptionID, actor string, now time.Time) error {
	return transition(ctx, pool, exceptionID, actor, now, "exception.claimed", func(status Status) (Status, error) {
		if status != StatusOpen {
			return "", fmt.Errorf("exception: %s is %s, not open", exceptionID, status)
		}
		return StatusOwned, nil
	}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE exception SET owned_by = $2 WHERE exception_id = $1`, exceptionID, actor)
		return err
	})
}

// Resolve marks a non-material exception resolved directly by an operator or
// approver, without going through the override/approval path. Use it for
// exceptions that turned out to need no material action — e.g. the
// counterpart arrived and a later reconciliation run would have matched it
// anyway.
func Resolve(ctx context.Context, pool *pgxpool.Pool, exceptionID, actor, reason string, now time.Time) error {
	return transition(ctx, pool, exceptionID, actor, now, "exception.resolved", func(status Status) (Status, error) {
		if status == StatusResolved || status == StatusOverridden {
			return "", fmt.Errorf("exception: %s is already %s", exceptionID, status)
		}
		return StatusResolved, nil
	}, nil)
}

func transition(ctx context.Context, pool *pgxpool.Pool, exceptionID, actor string, now time.Time, action string,
	next func(Status) (Status, error), extra func(pgx.Tx) error) error {

	if actor == "" {
		return errors.New("exception: actor is required — the audit chain records who acted")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("exception: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var status string
	if err := tx.QueryRow(ctx, `SELECT status FROM exception WHERE exception_id = $1 FOR UPDATE`, exceptionID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("exception: reading %s: %w", exceptionID, err)
	}

	newStatus, err := next(Status(status))
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `UPDATE exception SET status = $2, updated_at = $3 WHERE exception_id = $1`,
		exceptionID, string(newStatus), now); err != nil {
		return fmt.Errorf("exception: updating %s: %w", exceptionID, err)
	}
	if extra != nil {
		if err := extra(tx); err != nil {
			return fmt.Errorf("exception: updating %s: %w", exceptionID, err)
		}
	}

	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: actor, Action: action,
		SubjectType: "exception", SubjectID: exceptionID,
		Before: map[string]any{"status": status},
		After:  map[string]any{"status": string(newStatus)},
	}); err != nil {
		return err
	}

	return tx.Commit(ctx)
}
