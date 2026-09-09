// Command gen is the deterministic synthetic data generator.
//
//	go run ./cmd/gen --config config/generator.seed-a.yaml --out data/seed-a --truth truth/seed-a
//
// It is part of the evaluated solution, not a one-time preparation script: it
// is configuration-driven, tested for determinism, and it writes ground truth
// to a path the control binary has no flag to read.
//
// Implementation lands in milestone M2 (docs/BUILD-PHASES.md).
package main

import (
	"flag"
	"fmt"
	"os"

	"colending/internal/buildinfo"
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

	// Ground truth must never share a directory with the feeds. The control
	// binary is pointed at --out; nothing but `ctl evaluate` may see --truth.
	if *outDir != "" && *outDir == *truthDir {
		fmt.Fprintln(os.Stderr, "gen: --out and --truth must be different directories")
		os.Exit(1)
	}

	fmt.Fprintf(os.Stderr, "gen: not implemented yet (milestone M2 in docs/BUILD-PHASES.md)\n")
	fmt.Fprintf(os.Stderr, "     would read %q, write feeds to %q and ground truth to %q\n",
		*configPath, *outDir, *truthDir)
	os.Exit(1)
}
