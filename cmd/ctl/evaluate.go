package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"colending/internal/config"
	"colending/internal/evaluate"
	"colending/internal/store"
)

// runEvaluate scores the live database's reconciliation state against
// generator ground truth — the only command in this system that reads it.
// Nothing here writes back to reconciliation state: evaluation is read-only,
// brief §9's separation between deterministic results and how they are
// measured.
func runEvaluate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("evaluate", flag.ContinueOnError)
	truthDir := fs.String("truth", "", "ground-truth directory, e.g. truth/seed-a (required)")
	outDir := fs.String("out", "", "output directory for the scorecard and supporting files (required)")
	seedName := fs.String("seed", "", "label for this evaluation run, e.g. seed-a (defaults to --truth's base name)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *truthDir == "" || *outDir == "" {
		return errors.New("--truth and --out are required, e.g. --truth truth/seed-a --out reports/eval-seed-a")
	}
	if *seedName == "" {
		*seedName = baseName(*truthDir)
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

	truthPath := *truthDir + "/ground-truth.jsonl"
	truth, err := evaluate.LoadGroundTruth(truthPath)
	if err != nil {
		return err
	}

	res, err := evaluate.Run(ctx, pool, *seedName, truth, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return err
	}
	if err := evaluate.Write(res, *outDir); err != nil {
		return err
	}

	sc := res.Scorecard
	fmt.Printf("evaluate %s -> %s\n", *seedName, *outDir)
	fmt.Printf("  exact match       %d records, %s INR\n", sc.Phase1.ExactMatchRate.Count, sc.Phase1.ExactMatchRate.INR)
	fmt.Printf("  composite match   %d records, %s INR\n", sc.Phase1.CompositeMatchRate.Count, sc.Phase1.CompositeMatchRate.INR)
	fmt.Printf("  false matches     %d records, %s INR\n", sc.Phase1.FalseMatchExposure.Count, sc.Phase1.FalseMatchExposure.INR)
	fmt.Printf("  exception coverage %.1f%%\n", sc.Phase1.ExceptionCoveragePct*100)
	fmt.Printf("  straight-through   %.1f%%\n", sc.Phase1.StraightThroughRate*100)
	fmt.Printf("  control-total integrity  %d balanced, %d unbalanced, %s INR unaccounted\n",
		sc.Phase1.ControlTotalIntegrity.BalancedBatches, sc.Phase1.ControlTotalIntegrity.UnbalancedBatches, sc.Phase1.ControlTotalIntegrity.UnaccountedINR)
	if len(res.FalseMatches) > 0 {
		fmt.Printf("  %d false match(es) written to false-matches.jsonl\n", len(res.FalseMatches))
	}
	return nil
}

func baseName(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' || path[i] == '\\' {
			return path[i+1:]
		}
	}
	return path
}
