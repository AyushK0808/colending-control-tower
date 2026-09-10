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

func runReconcile(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	businessDate := fs.String("business-date", "", "business date this run is scoped to for reporting (YYYY-MM-DD); optional")
	actor := fs.String("actor", "", "who is running reconciliation (recorded in the audit chain)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *actor == "" {
		return errors.New("--actor is required: the audit chain records who reconciled")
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

	rules, ruleVersion, err := ruleset.ActiveRules(ctx, pool)
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}

	var bd *string
	if *businessDate != "" {
		bd = businessDate
	}

	rep, err := match.Reconcile(ctx, pool, rules, ruleVersion, *actor, bd, now)
	fmt.Print(rep.String())
	return err
}
