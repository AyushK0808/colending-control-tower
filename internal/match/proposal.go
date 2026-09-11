package match

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
)

// persistProposals writes brief §6 level 4's proposals: a score in
// [propose_threshold, accept_threshold). ON CONFLICT on the (canonical_id_a,
// canonical_id_b) identity means a rerun over an unchanged unresolved set
// writes nothing new — the same idempotency shape as match_group.
func persistProposals(ctx context.Context, pool *pgxpool.Pool, proposals []Proposal, runID, ruleVersion string, now time.Time) (int, error) {
	if len(proposals) == 0 {
		return 0, nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("match: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	n := 0
	for _, p := range proposals {
		features, err := json.Marshal(p.Features)
		if err != nil {
			return n, fmt.Errorf("match: marshalling features for proposal %s: %w", p.ProposalID, err)
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO match_proposal
				(proposal_id, canonical_id_a, canonical_id_b, score, features, threshold, rule_version, match_run_id, proposed_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (canonical_id_a, canonical_id_b) DO NOTHING`,
			p.ProposalID, p.CanonicalA, p.CanonicalB, p.Score, features, p.Threshold, ruleVersion, runID, now)
		if err != nil {
			return n, fmt.Errorf("match: writing proposal %s: %w", p.ProposalID, err)
		}
		if tag.RowsAffected() > 0 {
			n++
		}
	}
	return n, tx.Commit(ctx)
}

// ErrProposalNotFound is returned when the named proposal does not exist.
var ErrProposalNotFound = errors.New("match: no such proposal")

// ErrProposalAlreadyDecided is returned when the proposal has already left
// the pending state.
var ErrProposalAlreadyDecided = errors.New("match: proposal already confirmed or rejected")

// ConfirmResult reports what ConfirmProposal did.
type ConfirmResult struct {
	ProposalID   string
	MatchGroupID string
}

// ConfirmProposal is brief §6 level 4's critical rule enforced in code: a
// proposal below accept_threshold can enter match_member only through this
// function, called by an approver, and the match_group/match_member rows it
// creates are written in the same transaction as marking the proposal
// confirmed — no transition, no state change, the same rule every other
// write in this system already follows.
func ConfirmProposal(ctx context.Context, pool *pgxpool.Pool, proposalID, approverActor, ruleVersion string, now time.Time) (ConfirmResult, error) {
	if approverActor == "" {
		return ConfirmResult{}, errors.New("match: approverActor is required — the audit chain records who confirmed")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return ConfirmResult{}, fmt.Errorf("match: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var (
		canonicalA, canonicalB, status string
		score                          float64
		featuresRaw                    []byte
	)
	err = tx.QueryRow(ctx, `
		SELECT canonical_id_a, canonical_id_b, score, features, status
		FROM match_proposal WHERE proposal_id = $1 FOR UPDATE`, proposalID,
	).Scan(&canonicalA, &canonicalB, &score, &featuresRaw, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ConfirmResult{}, ErrProposalNotFound
	}
	if err != nil {
		return ConfirmResult{}, fmt.Errorf("match: reading proposal %s: %w", proposalID, err)
	}
	if status != "pending" {
		return ConfirmResult{}, ErrProposalAlreadyDecided
	}

	members := []Member{{CanonicalID: canonicalA}, {CanonicalID: canonicalB}}
	// Roles are resolved from canonical_event.source_system so the confirmed
	// group carries the same role vocabulary every other accepted match does.
	for i := range members {
		var source string
		if err := tx.QueryRow(ctx, `SELECT source_system FROM canonical_event WHERE canonical_id = $1`, members[i].CanonicalID).Scan(&source); err != nil {
			return ConfirmResult{}, fmt.Errorf("match: resolving role for %s: %w", members[i].CanonicalID, err)
		}
		members[i].Role = roleForSource(source)
	}
	groupID := groupID(LevelProbable, members)

	var features map[string]float64
	_ = json.Unmarshal(featuresRaw, &features)
	evidence, err := json.Marshal(map[string]any{
		"score": score, "features": features, "confirmed_by": approverActor, "proposal_id": proposalID,
	})
	if err != nil {
		return ConfirmResult{}, err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO match_group (match_group_id, level, evidence, rule_version, accepted_at, match_run_id)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (match_group_id) DO NOTHING`,
		groupID, string(LevelProbable), evidence, ruleVersion, now, "confirm-"+proposalID); err != nil {
		return ConfirmResult{}, fmt.Errorf("match: writing confirmed group %s: %w", groupID, err)
	}
	for _, m := range members {
		if _, err := tx.Exec(ctx, `
			INSERT INTO match_member (match_group_id, canonical_id, role) VALUES ($1,$2,$3)
			ON CONFLICT (match_group_id, canonical_id) DO NOTHING`,
			groupID, m.CanonicalID, string(m.Role)); err != nil {
			return ConfirmResult{}, fmt.Errorf("match: writing member %s: %w", m.CanonicalID, err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE canonical_event SET recon_state = 'matched', expires_at = NULL
			WHERE canonical_id = $1 AND recon_state != 'matched'`, m.CanonicalID); err != nil {
			return ConfirmResult{}, fmt.Errorf("match: transitioning %s to matched: %w", m.CanonicalID, err)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE match_proposal SET status = 'confirmed', confirmed_by = $2, confirmed_at = $3, match_group_id = $4
		WHERE proposal_id = $1`, proposalID, approverActor, now, groupID); err != nil {
		return ConfirmResult{}, fmt.Errorf("match: updating proposal %s: %w", proposalID, err)
	}

	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: approverActor, Action: "match.level4_confirmed",
		SubjectType: "match_proposal", SubjectID: proposalID,
		RuleVersion: ruleVersion,
		After: map[string]any{
			"match_group_id": groupID, "score": fmt.Sprintf("%.6f", score),
			"canonical_id_a": canonicalA, "canonical_id_b": canonicalB,
		},
		Reason: fmt.Sprintf("approver confirmed a level-4 probable match scoring %.4f", score),
	}); err != nil {
		return ConfirmResult{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return ConfirmResult{}, fmt.Errorf("match: commit: %w", err)
	}
	return ConfirmResult{ProposalID: proposalID, MatchGroupID: groupID}, nil
}

func roleForSource(source string) Role {
	switch source {
	case "originator":
		return RoleOriginator
	case "lms":
		return RoleLMS
	default:
		return RoleBankLeg
	}
}
