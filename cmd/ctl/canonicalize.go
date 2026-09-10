package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"colending/internal/canonical"
	"colending/internal/clock"
	"colending/internal/config"
	"colending/internal/metrics"
	"colending/internal/ruleset"
	"colending/internal/store"
)

func runCanonicalize(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("canonicalize", flag.ContinueOnError)
	actor := fs.String("actor", "", "who is running normalisation (recorded in the audit chain)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *actor == "" {
		return errors.New("--actor is required: the audit chain records who normalised")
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

	runID := canonical.RunID(now, ruleVersion)
	log := newLogger(env).With("run_id", runID, "rule_version", short12(ruleVersion))
	log.Info("canonicalize started")

	sampler := metrics.StartMemorySampler(50 * time.Millisecond)
	started := time.Now().UTC()
	rep, err := canonical.Run(ctx, pool, rules, ruleVersion, *actor, now)
	finished := time.Now().UTC()
	peak := sampler.Stop()

	fmt.Print(rep.String())
	if err != nil {
		log.Error("canonicalize failed", "error", err)
		return err
	}
	log.Info("canonicalize finished", "normalised", rep.Normalised, "skipped", rep.Skipped, "findings", rep.Findings)

	report := metrics.NewReport(rep.RunID, "canonicalize", ruleVersion, "", started)
	report.AddStage("canonicalize", started, finished, rep.Normalised)
	report.Finish(finished, rep.Normalised, peak)
	if err := metrics.Persist(ctx, pool, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not persist run metrics: %v\n", err)
	}
	if err := metrics.AppendJSON(metrics.DefaultReportPath, *report); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not write %s: %v\n", metrics.DefaultReportPath, err)
	}
	return nil
}

func runTrace(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("trace", flag.ContinueOnError)
	id := fs.String("id", "", "canonical_id to trace back to its source line")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *id == "" {
		return errors.New("--id is required, e.g. --id abcdefghijklmnopqrst")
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

	l, err := canonical.Trace(ctx, pool, *id)
	if err != nil {
		return err
	}
	fmt.Printf("canonical_id  %s\n", l.CanonicalID)
	fmt.Printf("partner       %s\n", l.Partner)
	fmt.Printf("source        %s\n", l.Source)
	fmt.Printf("raw_location  %s\n", l.RawLocation)
	fmt.Printf("payload_hash  %s\n", l.PayloadHash)
	fmt.Printf("file_sha256   %s\n", l.FileSHA256)
	fmt.Printf("raw_line      %s\n", l.RawLine)
	return nil
}
