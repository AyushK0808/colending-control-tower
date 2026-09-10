package exception

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/money"
)

// Decision is "close" or "hold".
type Decision string

const (
	DecisionClose Decision = "close"
	DecisionHold  Decision = "hold"
)

// BlockingItem is one exception holding a business date from closing. Brief
// §7: "A hold decision must identify the blocking records and value" — never
// merely a boolean.
type BlockingItem struct {
	ExceptionID    string
	Classification Classification
	Amount         money.Amount
	Overridable    bool
}

// CloseDecision is the reproducible close-or-hold result for one business
// date.
type CloseDecision struct {
	CloseID       string
	BusinessDate  string
	Decision      Decision
	BlockingItems []BlockingItem
	BlockingTotal money.Amount
	NoOp          bool
}

// Close evaluates the close-or-hold policy for a business date and records
// the decision.
//
// CloseID is derived from (business date, policy hash, rule version,
// decision, sorted blocking exception ids) — never allocated — so calling
// Close twice with nothing changed in between produces the same id and the
// second call is a provable no-op: it writes no new close_run row and no new
// "close.decided" audit entry. A close decision that differs from an earlier
// one for the same date (because an exception was since resolved or opened)
// gets a different id, because it is a different decision under different
// evidence, not a duplicate of the first.
func Close(ctx context.Context, pool *pgxpool.Pool, policy ClosePolicy, ruleVersion, businessDate, actor string, now time.Time) (CloseDecision, error) {
	if actor == "" {
		return CloseDecision{}, fmt.Errorf("exception: actor is required — the audit chain records who decided close")
	}

	statuses := make([]string, len(policy.BlockingStatuses))
	for i, s := range policy.BlockingStatuses {
		statuses[i] = string(s)
	}

	rows, err := pool.Query(ctx, `
		SELECT exception_id, classification, amount::text, overridable
		FROM exception
		WHERE business_date = $1 AND status = ANY($2)
		ORDER BY exception_id`, businessDate, statuses)
	if err != nil {
		return CloseDecision{}, fmt.Errorf("exception: reading blocking exceptions for %s: %w", businessDate, err)
	}
	var items []BlockingItem
	for rows.Next() {
		var it BlockingItem
		var class, amountText string
		if err := rows.Scan(&it.ExceptionID, &class, &amountText, &it.Overridable); err != nil {
			rows.Close()
			return CloseDecision{}, err
		}
		it.Classification = Classification(class)
		amt, err := money.ParseDecimal(amountText)
		if err != nil {
			rows.Close()
			return CloseDecision{}, fmt.Errorf("exception: %s has an unreadable amount %q: %w", it.ExceptionID, amountText, err)
		}
		it.Amount = amt
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return CloseDecision{}, err
	}
	rows.Close()

	decision := DecisionClose
	total := money.Zero
	ids := make([]string, 0, len(items))
	for _, it := range items {
		total = total.Add(it.Amount)
		ids = append(ids, it.ExceptionID)
	}
	if len(items) > 0 {
		decision = DecisionHold
	}
	sort.Strings(ids)

	closeID := "close-" + hash20(strings.Join([]string{
		businessDate, policy.Hash, ruleVersion, string(decision), strings.Join(ids, ","),
	}, "|"))

	out := CloseDecision{
		CloseID: closeID, BusinessDate: businessDate, Decision: decision,
		BlockingItems: items, BlockingTotal: total,
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return out, fmt.Errorf("exception: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	tag, err := tx.Exec(ctx, `
		INSERT INTO close_run (close_id, business_date, decided_at, actor, decision, policy_hash, rule_version, blocking_count, blocking_total)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		ON CONFLICT (close_id) DO NOTHING`,
		closeID, businessDate, now, actor, string(decision), policy.Hash, ruleVersion, len(items), total.String())
	if err != nil {
		return out, fmt.Errorf("exception: writing close_run: %w", err)
	}
	if tag.RowsAffected() == 0 {
		out.NoOp = true
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actor, Action: "close.decided_noop",
			SubjectType: "close_run", SubjectID: closeID,
			RuleVersion: ruleVersion,
			Reason:      fmt.Sprintf("business date %s already decided (%s) with unchanged evidence", businessDate, decision),
		}); err != nil {
			return out, err
		}
		if err := tx.Commit(ctx); err != nil {
			return out, fmt.Errorf("exception: commit: %w", err)
		}
		return out, nil
	}

	for _, it := range items {
		if _, err := tx.Exec(ctx, `
			INSERT INTO close_blocking_item (close_id, exception_id, classification, amount, overridable)
			VALUES ($1,$2,$3,$4,$5)`,
			closeID, it.ExceptionID, string(it.Classification), it.Amount.String(), it.Overridable); err != nil {
			return out, fmt.Errorf("exception: writing blocking item %s: %w", it.ExceptionID, err)
		}
	}

	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: actor, Action: "close.decided",
		SubjectType: "close_run", SubjectID: closeID,
		RuleVersion: ruleVersion,
		After: map[string]any{
			"business_date":  businessDate,
			"decision":       string(decision),
			"blocking_count": len(items),
			"blocking_total": total.String(),
		},
		Reason: fmt.Sprintf("%d blocking exception(s), %s INR", len(items), total),
	}); err != nil {
		return out, err
	}

	if err := tx.Commit(ctx); err != nil {
		return out, fmt.Errorf("exception: commit: %w", err)
	}
	return out, nil
}
