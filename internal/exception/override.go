package exception

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/authz"
	"colending/internal/money"
)

// ErrNotFound is returned when the named exception does not exist.
var ErrNotFound = errors.New("exception: not found")

// ErrNotOverridable is returned for a classification brief §7's ownership
// table marks as never overridable — control_total_mismatch, verbatim
// "close remains blocked". No caller, at any exposure and with any approver,
// may set this exception's status to overridden.
var ErrNotOverridable = errors.New("exception: this classification is not overridable — close remains blocked (config/ownership.yaml)")

// ErrAlreadyDecided is returned when the exception has already left the
// overridable states.
var ErrAlreadyDecided = errors.New("exception: already overridden or resolved")

// ErrApproverRequired is returned when the exposure is above the configured
// threshold and no distinct approver was supplied.
var ErrApproverRequired = errors.New("exception: an approver distinct from the operator is required above the configured exposure threshold")

// ErrApproverLacksPermission is returned when the named approver does not
// hold the approve permission.
var ErrApproverLacksPermission = errors.New("exception: the named approver does not hold approval permission")

// OverrideResult reports what Override did.
type OverrideResult struct {
	ExceptionID      string
	RequiredApprover bool
	ApproverUserID   string
	Threshold        money.Amount
	Amount           money.Amount
}

// Override records a material override of an exception's status, enforcing
// brief §8 segregation of duties at the handler level:
//
//   - a classification the ownership table marks non-overridable is always
//     refused, regardless of exposure or approver;
//   - at or below the configured exposure threshold, the acting operator may
//     override directly — no approver is required;
//   - above the threshold, approverUserID must name an identity distinct from
//     actorID who holds the approve permission; self-approval is refused and
//     the refusal itself is audited, never silently dropped.
func Override(ctx context.Context, pool *pgxpool.Pool, policy ClosePolicy, users *authz.PostgresProvider,
	exceptionID, actorID, approverUserID, reason string, now time.Time) (OverrideResult, error) {

	if actorID == "" {
		return OverrideResult{}, errors.New("exception: actor is required — the audit chain records who acted")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return OverrideResult{}, fmt.Errorf("exception: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var (
		amountText, classification, status string
		overridable                        bool
	)
	err = tx.QueryRow(ctx, `
		SELECT amount::text, classification, overridable, status
		FROM exception WHERE exception_id = $1 FOR UPDATE`, exceptionID,
	).Scan(&amountText, &classification, &overridable, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return OverrideResult{}, ErrNotFound
	}
	if err != nil {
		return OverrideResult{}, fmt.Errorf("exception: reading %s: %w", exceptionID, err)
	}
	amount, err := money.ParseDecimal(amountText)
	if err != nil {
		return OverrideResult{}, fmt.Errorf("exception: %s has an unreadable amount %q: %w", exceptionID, amountText, err)
	}

	res := OverrideResult{ExceptionID: exceptionID, Threshold: policy.OverrideApprovalThreshold, Amount: amount}

	if !overridable {
		if _, aerr := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actorID, Action: "exception.override.refused_not_overridable",
			SubjectType: "exception", SubjectID: exceptionID,
			Before: map[string]any{"status": status},
			Reason: fmt.Sprintf("classification %s is not overridable per config/ownership.yaml; requested by %s", classification, actorID),
		}); aerr != nil {
			return OverrideResult{}, aerr
		}
		if cerr := tx.Commit(ctx); cerr != nil {
			return OverrideResult{}, fmt.Errorf("exception: commit: %w", cerr)
		}
		return res, ErrNotOverridable
	}

	if Status(status) == StatusOverridden || Status(status) == StatusResolved {
		_ = tx.Rollback(ctx)
		return res, ErrAlreadyDecided
	}

	res.RequiredApprover = amount.Cmp(policy.OverrideApprovalThreshold) > 0

	approver := actorID
	if res.RequiredApprover {
		if approverUserID == "" {
			if _, aerr := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
				OccurredAt: now, Actor: actorID, Action: "exception.override.refused_approver_required",
				SubjectType: "exception", SubjectID: exceptionID,
				Before: map[string]any{"status": status},
				Reason: fmt.Sprintf("exposure %s exceeds the configured threshold %s; no approver was supplied", amount, policy.OverrideApprovalThreshold),
			}); aerr != nil {
				return OverrideResult{}, aerr
			}
			if cerr := tx.Commit(ctx); cerr != nil {
				return OverrideResult{}, fmt.Errorf("exception: commit: %w", cerr)
			}
			return res, ErrApproverRequired
		}

		// Segregation of duties, enforced at the handler: the same function
		// every material approval path in this system calls through. The
		// refusal is audited before the function returns — a refused
		// self-approval attempt is evidence, not a dropped request.
		if sodErr := authz.CheckSegregationOfDuties(actorID, approverUserID, exceptionID); sodErr != nil {
			if _, aerr := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
				OccurredAt: now, Actor: actorID, Action: "exception.override.self_approval_refused",
				SubjectType: "exception", SubjectID: exceptionID,
				Before: map[string]any{"status": status},
				After:  map[string]any{"requested_by": actorID, "attempted_approver": approverUserID},
				Reason: sodErr.Error(),
			}); aerr != nil {
				return OverrideResult{}, aerr
			}
			if cerr := tx.Commit(ctx); cerr != nil {
				return OverrideResult{}, fmt.Errorf("exception: commit: %w", cerr)
			}
			return res, sodErr
		}

		approverIdentity, lerr := users.Lookup(ctx, approverUserID)
		if lerr != nil || !approverIdentity.Can(authz.PermApprove) {
			if _, aerr := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
				OccurredAt: now, Actor: actorID, Action: "exception.override.refused_approver_lacks_permission",
				SubjectType: "exception", SubjectID: exceptionID,
				Before: map[string]any{"status": status},
				After:  map[string]any{"requested_by": actorID, "attempted_approver": approverUserID},
				Reason: fmt.Sprintf("%s does not hold approval permission", approverUserID),
			}); aerr != nil {
				return OverrideResult{}, aerr
			}
			if cerr := tx.Commit(ctx); cerr != nil {
				return OverrideResult{}, fmt.Errorf("exception: commit: %w", cerr)
			}
			return res, ErrApproverLacksPermission
		}
		approver = approverUserID
	}
	res.ApproverUserID = approver

	if _, err := tx.Exec(ctx, `UPDATE exception SET status = 'overridden', updated_at = $2 WHERE exception_id = $1`,
		exceptionID, now); err != nil {
		return OverrideResult{}, fmt.Errorf("exception: updating %s: %w", exceptionID, err)
	}

	after := map[string]any{"status": "overridden", "requested_by": actorID}
	if res.RequiredApprover {
		after["approved_by"] = approver
	}
	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: approver, Action: "exception.override.approved",
		SubjectType: "exception", SubjectID: exceptionID,
		Before: map[string]any{"status": status},
		After:  after,
		Reason: reason,
	}); err != nil {
		return OverrideResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return OverrideResult{}, fmt.Errorf("exception: commit: %w", err)
	}
	return res, nil
}
