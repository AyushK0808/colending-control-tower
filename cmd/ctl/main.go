// Command ctl is the Co-lending Control Tower control binary.
//
// It carries every operator action — migrate, activate a ruleset, advance the
// simulated clock, ingest, reconcile, verify, close, evaluate, serve — so that
// there is exactly one entry point to audit and one to document.
//
//	go run ./cmd/ctl <command> [flags]
//
// Unimplemented commands report the milestone that will deliver them rather
// than failing obscurely or, worse, silently succeeding.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"text/tabwriter"

	"colending/internal/buildinfo"
	"colending/internal/config"
	"colending/internal/doctor"
)

type command struct {
	name    string
	args    string
	summary string
	// milestone is empty for implemented commands, otherwise the milestone in
	// docs/BUILD-PHASES.md that delivers it.
	milestone string
	run       func(ctx context.Context, args []string) error
}

func commands() []command {
	return []command{
		{name: "version", summary: "print build identity", run: runVersion},
		{name: "doctor", summary: "check that configured dependencies are reachable", run: runDoctor},

		{name: "migrate", summary: "apply forward-only schema migrations", run: runMigrate},
		{name: "users", args: "seed --file <yaml> --actor <user>", summary: "seed the operator directory from config", run: runUsers},
		{name: "verify", args: "chain", summary: "verify the audit hash chain", run: runVerify},
		{name: "serve", args: "--addr <addr>", summary: "serve the API and embedded UI", run: runServe},

		{name: "ruleset", args: "activate --file <yaml> --actor <user>", summary: "hash and activate a ruleset version", run: runRuleset},
		{name: "clock", args: "set --to <rfc3339>|advance --by <duration> --actor <user>", summary: "move the simulated clock", run: runClock},
		{name: "ingest", args: "--dir <path> --actor <user>", summary: "validate and ingest source feeds", run: runIngest},
		{name: "canonicalize", args: "--actor <user>", summary: "normalise accepted source records to the canonical model", run: runCanonicalize},
		{name: "trace", args: "--id <canonical_id>", summary: "retrieve the untouched source line behind a canonical event", run: runTrace},
		{name: "reconcile", args: "[--business-date <date>] --actor <user>", summary: "run the deterministic reconciliation", run: runReconcile},
		{name: "exceptions", args: "sync|list|override|comment ...", summary: "sync, list, override and comment on the exception queue", run: runExceptions},
		{name: "proposals", args: "list|confirm --id <id> --actor <approver>", summary: "list and confirm M11 level-4 probable-match proposals", run: runProposals},
		{name: "trends", summary: "partner trends: which partner repeatedly creates exceptions, by class, over time", run: runTrends},
		{name: "close", args: "--business-date <date> --actor <user>", summary: "produce a reproducible close-or-hold decision", run: runClose},
		{name: "evaluate", args: "--truth <dir> --out <dir> [--seed <name>]", summary: "score the live database against generator ground truth", run: runEvaluate},
		{name: "demo", args: "--seed a|b|c [--reset]", summary: "run the full documented flow for one seed end to end: generate, ingest, reconcile, close, evaluate", run: runDemo},
		{name: "db", args: "reset --i-understand-this-destroys-the-audit-chain", summary: "sandbox only: truncate every table so another seed can be run", run: runDB},
	}
}

func main() {
	if err := run(); err != nil {
		if errors.Is(err, context.Canceled) {
			// Operator pressed Ctrl-C. Not a failure.
			os.Exit(130)
		}
		fmt.Fprintf(os.Stderr, "ctl: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	flag.Usage = usage
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 {
		usage()
		return errors.New("no command given")
	}

	name := args[0]
	for _, c := range commands() {
		if c.name != name {
			continue
		}
		if c.milestone != "" {
			return fmt.Errorf("command %q is not implemented yet (milestone %s in docs/BUILD-PHASES.md)", name, c.milestone)
		}

		// Cancel on interrupt so a long run stops between transactions rather
		// than mid-write.
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return c.run(ctx, args[1:])
	}

	usage()
	return fmt.Errorf("unknown command %q", name)
}

func usage() {
	w := tabwriter.NewWriter(os.Stderr, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "Co-lending Control Tower %s\n\n", buildinfo.Get().Version)
	fmt.Fprintf(w, "Usage:\tgo run ./cmd/ctl <command> [flags]\n\n")
	fmt.Fprintf(w, "Commands:\n")
	for _, c := range commands() {
		invocation := c.name
		if c.args != "" {
			invocation += " " + c.args
		}
		status := ""
		if c.milestone != "" {
			status = "\t(pending " + c.milestone + ")"
		}
		fmt.Fprintf(w, "  %s\t%s%s\n", invocation, c.summary, status)
	}
	fmt.Fprintf(w, "\nConfiguration is read from the environment, seeded from .env.\n")
	fmt.Fprintf(w, "See .env.example. Financial rules live in config/ruleset.*.yaml, not here.\n")
	w.Flush()
}

func runVersion(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	short := fs.Bool("short", false, "print only the version string")
	if err := fs.Parse(args); err != nil {
		return err
	}
	info := buildinfo.Get()
	if *short {
		fmt.Println(info.Version)
		return nil
	}
	fmt.Print(info.String())
	return nil
}

func runDoctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}

	env, err := config.Load()
	if err != nil {
		return err
	}

	report := doctor.Run(ctx, env)
	fmt.Print(report.String())
	if !report.OK() {
		return errors.New("one or more required dependencies are unreachable")
	}
	return nil
}
