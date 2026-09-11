package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"colending/internal/clock"
	"colending/internal/config"
	"colending/internal/match"
	"colending/internal/ruleset"
	"colending/internal/store"
)

// runProposals is the M11 CLI surface for brief §6 level 4: listing
// match_proposal rows and confirming one as an approver. There is
// deliberately no httpapi route for this yet — the confirm flow is
// exercised end to end here and in internal/match's DB tests; wiring it into
// the UI is future work (see docs/DECISION-LOG.md).
func runProposals(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ctl proposals list | confirm --id <id> --actor <approver>")
	}
	switch args[0] {
	case "list":
		return runProposalsList(ctx, args[1:])
	case "confirm":
		return runProposalsConfirm(ctx, args[1:])
	default:
		return fmt.Errorf("unknown proposals subcommand %q", args[0])
	}
}

func runProposalsList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("proposals list", flag.ContinueOnError)
	status := fs.String("status", "pending", "filter by status (pending, confirmed, rejected, or empty for all)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	env, err := config.Load()
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	rows, err := pool.Query(ctx, `
		SELECT proposal_id, canonical_id_a, canonical_id_b, score, threshold, status, proposed_at
		FROM match_proposal
		WHERE $1 = '' OR status = $1
		ORDER BY score DESC`, *status)
	if err != nil {
		return err
	}
	defer rows.Close()

	n := 0
	for rows.Next() {
		var id, a, b, st string
		var score, threshold float64
		var proposedAt any
		if err := rows.Scan(&id, &a, &b, &score, &threshold, &st, &proposedAt); err != nil {
			return err
		}
		fmt.Printf("%s  %s <-> %s  score=%.4f threshold=%.4f  %s\n", id, a, b, score, threshold, st)
		n++
	}
	if n == 0 {
		fmt.Println("no proposals match")
	}
	return rows.Err()
}

func runProposalsConfirm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("proposals confirm", flag.ContinueOnError)
	id := fs.String("id", "", "proposal id")
	actor := fs.String("actor", "", "approver confirming this proposal (recorded in the audit chain)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" || *actor == "" {
		return errors.New("--id and --actor are required")
	}

	env, err := config.Load()
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	_, ruleVersion, err := ruleset.ActiveRules(ctx, pool)
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}

	res, err := match.ConfirmProposal(ctx, pool, *id, *actor, ruleVersion, now)
	if err != nil {
		return err
	}
	fmt.Printf("confirmed %s -> match_group %s\n", res.ProposalID, res.MatchGroupID)
	return nil
}
