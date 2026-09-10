package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"colending/internal/clock"
	"colending/internal/config"
	"colending/internal/match"
	"colending/internal/metrics"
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
	reportDate := ""
	if bd != nil {
		reportDate = *bd
	}

	// runID is computable before the run starts — match.Reconcile derives the
	// identical value from the same (now, ruleVersion) pair — so the scoped
	// logger below carries run_id on every line this command emits, including
	// the "started" line written before Reconcile has returned anything.
	runID := match.RunID(now, ruleVersion)
	log := newLogger(env).With("run_id", runID, "rule_version", short12(ruleVersion), "business_date", reportDate)
	log.Info("reconcile started")

	sampler := metrics.StartMemorySampler(50 * time.Millisecond)
	started := time.Now().UTC()
	rep, err := match.Reconcile(ctx, pool, rules, ruleVersion, *actor, bd, now)
	finished := time.Now().UTC()
	peak := sampler.Stop()

	fmt.Print(rep.String())
	if err != nil {
		log.Error("reconcile failed", "error", err)
		return err
	}
	log.Info("reconcile finished",
		"candidates", rep.CandidateCount, "newly_pending", rep.NewlyPending, "newly_unresolved", rep.NewlyUnresolved,
		"control_equation_ok", rep.Assertion.OK())
	rowsProcessed := rep.CandidateCount
	report := metrics.NewReport(rep.RunID, "reconcile", ruleVersion, reportDate, started)
	report.AddStage("reconcile", started, finished, rowsProcessed)
	report.Finish(finished, rowsProcessed, peak)
	if err := metrics.Persist(ctx, pool, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not persist run metrics: %v\n", err)
	}
	if err := metrics.AppendJSON(metrics.DefaultReportPath, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write %s: %v\n", metrics.DefaultReportPath, err)
	}
	return nil
}
