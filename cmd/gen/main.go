// Command gen is the deterministic synthetic data generator.
//
//	go run ./cmd/gen --config config/generator.seed-a.yaml --out data/seed-a --truth truth/seed-a
//
// It is part of the evaluated solution, not a one-time preparation script: it
// is configuration-driven, tested for determinism, and it writes ground truth
// to a path the control binary has no flag to read.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"colending/internal/buildinfo"
	"colending/internal/generator"
)

func main() {
	var (
		configPath = flag.String("config", "", "generator configuration (required)")
		outDir     = flag.String("out", "", "directory for generated source feeds (required)")
		truthDir   = flag.String("truth", "", "directory for ground truth — kept separate from --out on purpose (required)")
		showVer    = flag.Bool("version", false, "print build identity and exit")
	)
	flag.Parse()

	if *showVer {
		fmt.Print(buildinfo.Get().String())
		return
	}

	if *configPath == "" || *outDir == "" || *truthDir == "" {
		fmt.Fprintln(os.Stderr, "usage: gen --config <yaml> --out <dir> --truth <dir>")
		os.Exit(1)
	}
	// Ground truth must never share a directory with the feeds. The control
	// binary is pointed at --out; nothing but `ctl evaluate` may see --truth.
	if *outDir == *truthDir {
		fmt.Fprintln(os.Stderr, "gen: --out and --truth must be different directories")
		os.Exit(1)
	}

	if err := run(*configPath, *outDir, *truthDir); err != nil {
		fmt.Fprintf(os.Stderr, "gen: %v\n", err)
		os.Exit(1)
	}
}

func run(configPath, outDir, truthDir string) error {
	cfg, configHash, err := generator.LoadWithHash(configPath)
	if err != nil {
		return err
	}

	res, err := generator.Generate(cfg)
	if err != nil {
		return err
	}

	if err := os.RemoveAll(outDir); err != nil {
		return fmt.Errorf("clearing %s: %w", outDir, err)
	}
	if err := os.RemoveAll(truthDir); err != nil {
		return fmt.Errorf("clearing %s: %w", truthDir, err)
	}

	if err := generator.WriteFiles(res, outDir); err != nil {
		return err
	}
	if err := generator.WriteGroundTruth(res.GroundTruth, truthDir); err != nil {
		return err
	}

	manifest := generator.BuildManifest(cfg, configHash, res)
	if err := generator.WriteJSON(filepath.Join(truthDir, "manifest.json"), manifest); err != nil {
		return err
	}
	report := generator.BuildQualityReport(cfg, res)
	if err := generator.WriteJSON(filepath.Join(outDir, "quality-report.json"), report); err != nil {
		return err
	}

	fmt.Printf("generated %d instructions, %d source records across %d partners\n",
		manifest.InstructionCount, manifest.SourceRecordCount, len(res.Partners))
	fmt.Printf("  feeds:        %s\n", outDir)
	fmt.Printf("  ground truth: %s\n", truthDir)
	fmt.Printf("  config hash:  %s\n", configHash[:12])
	return nil
}
