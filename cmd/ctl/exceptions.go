package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"colending/internal/authz"
	"colending/internal/clock"
	"colending/internal/config"
	"colending/internal/exception"
	"colending/internal/metrics"
	"colending/internal/priority"
	"colending/internal/ruleset"
	"colending/internal/store"
)

func runExceptions(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ctl exceptions sync --actor <user> | list [--status <s>] [--explain] | explain --a <id> --b <id> | override --id <id> --actor <user> [--approver <user>] --reason <text> | comment --id <id> --actor <user> --body <text>")
	}
	switch args[0] {
	case "sync":
		return runExceptionsSync(ctx, args[1:])
	case "list":
		return runExceptionsList(ctx, args[1:])
	case "explain":
		return runExceptionsExplain(ctx, args[1:])
	case "override":
		return runExceptionsOverride(ctx, args[1:])
	case "comment":
		return runExceptionsComment(ctx, args[1:])
	default:
		return fmt.Errorf("unknown exceptions subcommand %q", args[0])
	}
}

func runExceptionsSync(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("exceptions sync", flag.ContinueOnError)
	ownershipFile := fs.String("ownership", "config/ownership.yaml", "ownership routing file")
	actor := fs.String("actor", "", "who is running the sync (recorded in the audit chain)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *actor == "" {
		return errors.New("--actor is required: the audit chain records who synced the exception queue")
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

	ownership, err := exception.LoadOwnership(*ownershipFile)
	if err != nil {
		return err
	}
	_, ruleVersion, err := ruleset.ActiveRules(ctx, pool)
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}

	runID := exception.SyncRunID(now)
	log := newLogger(env).With("run_id", runID, "rule_version", short12(ruleVersion))
	log.Info("exception sync started")

	sampler := metrics.StartMemorySampler(50 * time.Millisecond)
	started := time.Now().UTC()
	rep, err := exception.Sync(ctx, pool, ownership, ruleVersion, *actor, now)
	finished := time.Now().UTC()
	peak := sampler.Stop()
	if err != nil {
		log.Error("exception sync failed", "error", err)
		return err
	}
	fmt.Printf("exception sync %s: %d unresolved event(s) seen, %d exception(s) opened (%d control-total), %d already open\n",
		rep.RunID, rep.EventsSeen, rep.Opened, rep.ControlTotal, rep.AlreadyOpen)
	log.Info("exception sync finished", "events_seen", rep.EventsSeen, "opened", rep.Opened, "control_total", rep.ControlTotal)

	report := metrics.NewReport(rep.RunID, "exception_sync", ruleVersion, "", started)
	report.AddStage("exception_sync", started, finished, rep.EventsSeen)
	report.Finish(finished, rep.EventsSeen, peak)
	if err := metrics.Persist(ctx, pool, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not persist run metrics: %v\n", err)
	}
	if err := metrics.AppendJSON(metrics.DefaultReportPath, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write %s: %v\n", metrics.DefaultReportPath, err)
	}
	return nil
}

func runExceptionsList(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("exceptions list", flag.ContinueOnError)
	status := fs.String("status", "", "filter by status")
	classification := fs.String("classification", "", "filter by classification")
	businessDate := fs.String("business-date", "", "filter by business date (YYYY-MM-DD)")
	explain := fs.Bool("explain", false, "print the per-factor priority breakdown under every row")
	priorityFile := fs.String("priority", priority.DefaultPath, "priority model file")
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

	cfg, err := priority.Load(*priorityFile)
	if err != nil {
		return err
	}
	policy, err := exception.LoadClosePolicy("config/close-policy.yaml")
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}

	list, err := exception.ListRanked(ctx, pool, exception.Filter{
		Status: exception.Status(*status), Classification: exception.Classification(*classification), BusinessDate: *businessDate,
	}, cfg, policy, now)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("no exceptions match")
		return nil
	}
	fmt.Printf("priority model %s (%s), %d exception(s), highest first\n", cfg.Name, cfg.Hash[:12], len(list))
	for i, e := range list {
		fmt.Printf("%3d  %.4f  %s  %-34s  %-16s  %-6s  %s %s  owner=%s  overridable=%v\n",
			i+1, e.Ranking.Score, e.ExceptionID, e.Classification, e.Status, e.Priority, e.Amount, e.Currency, e.Owner, e.Overridable)
		if *explain {
			for _, f := range e.Ranking.Factors {
				fmt.Printf("           %-22s %.4f = %.2f × %.3f   (%s)\n", f.Name, f.Contribution, f.Weight, f.Scaled, f.Raw)
			}
		}
	}
	return nil
}

// runExceptionsExplain answers brief §7's "why this one is above that one".
func runExceptionsExplain(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("exceptions explain", flag.ContinueOnError)
	a := fs.String("a", "", "exception id expected to rank higher")
	b := fs.String("b", "", "exception id to compare against")
	priorityFile := fs.String("priority", priority.DefaultPath, "priority model file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *a == "" || *b == "" {
		return errors.New("--a and --b are required")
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

	cfg, err := priority.Load(*priorityFile)
	if err != nil {
		return err
	}
	policy, err := exception.LoadClosePolicy("config/close-policy.yaml")
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}
	cmp, err := exception.Compare(ctx, pool, *a, *b, cfg, policy, now)
	if err != nil {
		return err
	}
	fmt.Println(cmp.Summary)
	fmt.Printf("model %s (%s)\n", cfg.Name, cfg.Hash[:12])
	for _, d := range cmp.ByFactor {
		fmt.Printf("  %-22s %+.4f   %s  vs  %s\n", d.Name, d.Contribution, d.AboveRaw, d.BelowRaw)
	}
	return nil
}

// runTrends prints brief §2's partner-management answer: which partner
// repeatedly creates exceptions, by class, over business dates.
func runTrends(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("trends", flag.ContinueOnError)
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

	policy, err := exception.LoadClosePolicy("config/close-policy.yaml")
	if err != nil {
		return err
	}
	trends, err := exception.PartnerTrends(ctx, pool, policy)
	if err != nil {
		return err
	}
	if len(trends) == 0 {
		fmt.Println("no exceptions recorded")
		return nil
	}
	for _, t := range trends {
		fmt.Printf("%s  total=%d open=%d  total_inr=%s open_inr=%s", t.Partner, t.Total, t.Open, t.TotalINR, t.OpenINR)
		if len(t.Repeat) > 0 {
			fmt.Printf("  REPEAT: %v", t.Repeat)
		}
		fmt.Println()
		for _, c := range t.ByClass {
			fmt.Printf("    %-36s total=%-4d open=%-4d inr=%s\n", c.Classification, c.Total, c.Open, c.INR)
		}
		for _, d := range t.ByDate {
			fmt.Printf("    %s  %d exception(s)  inr=%s\n", d.BusinessDate, d.Count, d.INR)
		}
	}
	return nil
}

func runExceptionsOverride(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("exceptions override", flag.ContinueOnError)
	id := fs.String("id", "", "exception id")
	actor := fs.String("actor", "", "who is requesting the override (recorded in the audit chain)")
	approver := fs.String("approver", "", "approver user id, required above the configured exposure threshold")
	reason := fs.String("reason", "", "override reason")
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

	policy, err := exception.LoadClosePolicy("config/close-policy.yaml")
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}
	users := authz.NewPostgresProvider(pool)

	res, err := exception.Override(ctx, pool, policy, users, *id, *actor, *approver, *reason, now)
	if err != nil {
		return err
	}
	fmt.Printf("exception %s overridden (approver required: %v, approver: %s)\n", res.ExceptionID, res.RequiredApprover, res.ApproverUserID)
	return nil
}

func runExceptionsComment(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("exceptions comment", flag.ContinueOnError)
	id := fs.String("id", "", "exception id")
	actor := fs.String("actor", "", "who is commenting")
	body := fs.String("body", "", "comment body")
	attachment := fs.String("attachment", "", "attachment or evidence reference (a URL or object key, never the binary)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" || *actor == "" || *body == "" {
		return errors.New("--id, --actor and --body are required")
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

	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}
	c, err := exception.AddComment(ctx, pool, *id, *actor, *body, *attachment, now)
	if err != nil {
		return err
	}
	fmt.Printf("comment %d added to %s\n", c.CommentID, *id)
	return nil
}

func runClose(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("close", flag.ContinueOnError)
	businessDate := fs.String("business-date", "", "business date to decide close-or-hold for (YYYY-MM-DD)")
	actor := fs.String("actor", "", "who is deciding close (recorded in the audit chain)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *businessDate == "" || *actor == "" {
		return errors.New("--business-date and --actor are required")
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

	policy, err := exception.LoadClosePolicy("config/close-policy.yaml")
	if err != nil {
		return err
	}
	_, ruleVersion, err := ruleset.ActiveRules(ctx, pool)
	if err != nil {
		return err
	}
	now, err := clock.New(pool).Now(ctx)
	if err != nil {
		return err
	}

	log := newLogger(env).With("rule_version", short12(ruleVersion), "business_date", *businessDate)
	log.Info("close started")

	sampler := metrics.StartMemorySampler(50 * time.Millisecond)
	started := time.Now().UTC()
	dec, err := exception.Close(ctx, pool, policy, ruleVersion, *businessDate, *actor, now)
	finished := time.Now().UTC()
	peak := sampler.Stop()
	if err != nil {
		log.Error("close failed", "error", err)
		return err
	}
	log = log.With("run_id", dec.CloseID)
	fmt.Printf("close %s: %s for business date %s (no-op: %v)\n", dec.CloseID, dec.Decision, dec.BusinessDate, dec.NoOp)
	log.Info("close finished", "decision", string(dec.Decision), "blocking_count", len(dec.BlockingItems), "no_op", dec.NoOp)

	report := metrics.NewReport(dec.CloseID, "close", ruleVersion, dec.BusinessDate, started)
	report.AddStage("close", started, finished, len(dec.BlockingItems))
	report.Finish(finished, len(dec.BlockingItems), peak)
	if err := metrics.Persist(ctx, pool, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not persist run metrics: %v\n", err)
	}
	if err := metrics.AppendJSON(metrics.DefaultReportPath, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write %s: %v\n", metrics.DefaultReportPath, err)
	}
	if dec.Decision == exception.DecisionHold {
		// The complete list is the close_blocking_item table and the Close
		// view; the terminal shows the first few so a long queue does not
		// bury the decision line above it.
		const echo = 25
		fmt.Printf("  blocking %d exception(s), %s INR total:\n", len(dec.BlockingItems), dec.BlockingTotal)
		for i, it := range dec.BlockingItems {
			if i == echo {
				fmt.Printf("    … and %d more (every one is recorded on close_run %s and listed in the Close view)\n", len(dec.BlockingItems)-echo, dec.CloseID)
				break
			}
			fmt.Printf("    %s  %-30s  %s  overridable=%v\n", it.ExceptionID, it.Classification, it.Amount, it.Overridable)
		}
	}
	return nil
}
