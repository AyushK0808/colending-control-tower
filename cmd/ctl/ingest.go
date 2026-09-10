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
	"colending/internal/contracts"
	"colending/internal/ingest"
	"colending/internal/metrics"
	"colending/internal/queue"
	"colending/internal/ruleset"
	"colending/internal/store"
)

func runIngest(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ContinueOnError)
	dir := fs.String("dir", "", "directory of partner feeds, laid out as <dir>/<partner>/<file>")
	contractFile := fs.String("contracts", "config/partners.yaml", "partner ingestion contracts")
	actor := fs.String("actor", "", "who is running the ingestion (recorded in the audit chain)")
	dryRun := fs.Bool("dry-run", false, "plan and report without writing anything")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		return errors.New("--dir is required, e.g. --dir data/seed-a")
	}
	if *actor == "" && !*dryRun {
		return errors.New("--actor is required: the audit chain records who ingested")
	}

	set, err := contracts.Load(*contractFile)
	if err != nil {
		return err
	}

	// A dry run touches no infrastructure at all. Everything that decides an
	// outcome is a pure function of the file bytes, the contract and the
	// ruleset window, so a reviewer can see exactly what a run would do
	// before any of it is written.
	if *dryRun {
		rules, err := ruleset.LoadFile("config/ruleset.baseline.yaml")
		if err != nil {
			return err
		}
		typed, err := rules.Rules()
		if err != nil {
			return err
		}
		w, err := window(typed.Reconciliation)
		if err != nil {
			return err
		}
		plan, err := ingest.BuildPlan(*dir, set, w)
		if err != nil {
			return err
		}
		printPlan(plan)
		return nil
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
	w, err := window(rules.Reconciliation)
	if err != nil {
		return err
	}

	// Ingestion files records on business dates, so it reads the simulated
	// clock like every other financial operation. Nothing here calls
	// time.Now.
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}

	plan, err := ingest.BuildPlan(*dir, set, w)
	if err != nil {
		return err
	}

	q, err := openQueue(ctx, env)
	if err != nil {
		return err
	}
	defer q.Close()

	runID := ingest.RunID(now, plan)
	log := newLogger(env).With("run_id", runID, "rule_version", short12(ruleVersion))
	log.Info("ingest started", "files", len(plan.Files), "batches", len(plan.Batches))
	for _, b := range plan.Batches {
		log.Info("batch planned", "batch_id", b.BatchID, "partner", b.Partner, "source", b.Source, "received_count", b.ReceivedCount)
	}

	sampler := metrics.StartMemorySampler(50 * time.Millisecond)
	started := time.Now().UTC()
	rep, err := ingest.Run(ctx, pool, q, plan, ruleVersion, *actor, now)
	finished := time.Now().UTC()
	peak := sampler.Stop()

	fmt.Print(rep.String())
	if err != nil {
		log.Error("ingest failed", "error", err)
		return err
	}
	log.Info("ingest finished", "rows_accepted", rep.RowsAccepted, "rows_quarantined", rep.RowsQuarantined, "batches_sealed", rep.BatchesSealed)
	printFindings(plan)

	report := metrics.NewReport(rep.RunID, "ingest", ruleVersion, "", started)
	report.AddStage("ingest", started, finished, rep.RowsAccepted+rep.RowsQuarantined)
	report.Finish(finished, rep.RowsAccepted+rep.RowsQuarantined, peak)
	if err := metrics.Persist(ctx, pool, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not persist run metrics: %v\n", err)
	}
	if err := metrics.AppendJSON(metrics.DefaultReportPath, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write %s: %v\n", metrics.DefaultReportPath, err)
	}
	return nil
}

// openQueue selects the transport. Both implementations run the same code
// path; the in-process one is the default because it removes a process from
// the reproducibility argument.
func openQueue(ctx context.Context, env config.Env) (queue.Queue, error) {
	if !env.RedisEnabled {
		return queue.NewInProcess(), nil
	}
	return queue.NewRedisStream(ctx, env.RedisURL, "colending:ingest", "ingest", "ctl")
}

func window(r ruleset.Reconciliation) (ingest.Window, error) {
	loc, err := r.Location()
	if err != nil {
		return ingest.Window{}, err
	}
	cutoff, err := r.CutoffMinute()
	if err != nil {
		return ingest.Window{}, err
	}
	return ingest.Window{Loc: loc, CutoffMinute: cutoff}, nil
}

func printPlan(plan ingest.Plan) {
	c := plan.Counts()
	fmt.Printf("dry run over %s (contract %s)\n", plan.Dir, plan.ContractHash[:12])
	fmt.Printf("  files        %d, %d would be rejected whole\n", c.Files, c.FilesFailed)
	fmt.Printf("  records      %d accepted, %d quarantined\n", c.Accepted, c.Quarantined)
	fmt.Printf("  batches      %d\n", c.Batches)
	for _, b := range plan.Batches {
		verdict := "not assertable"
		switch {
		case b.Assertable && b.OK:
			verdict = "balanced"
		case b.Assertable:
			verdict = "MISMATCH"
		}
		fmt.Printf("    %-14s %-10s %-34s %5d received  %16s  %s\n",
			b.Partner, b.Source, b.BatchID, b.ReceivedCount, b.ReceivedTotal, verdict)
	}
	printFindings(plan)
}

func printFindings(plan ingest.Plan) {
	if len(plan.Findings) == 0 {
		return
	}
	byCode := map[string]int{}
	for _, f := range plan.Findings {
		byCode[f.Code]++
	}
	fmt.Fprintf(os.Stderr, "\nfindings\n")
	for _, code := range []string{
		ingest.FindingDuplicateBusinessEvent,
		ingest.FindingControlTotalMismatch,
		ingest.FindingControlTotalNotAssertable,
		ingest.ReasonTruncatedFile,
	} {
		if n := byCode[code]; n > 0 {
			fmt.Fprintf(os.Stderr, "  %-32s %d\n", code, n)
		}
	}
}
