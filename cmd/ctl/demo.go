package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"colending/internal/audit"
	"colending/internal/config"
	"colending/internal/generator"
	"colending/internal/store"
)

// runDemo is brief §10's "one-command generation, startup, test and
// evaluation": the full documented flow for one seed, end to end, each step
// being exactly the command the README documents — runIngest, runReconcile
// and the rest are called with the same argument lists a person would type,
// so what the demo does and what the README says are one thing.
//
// Steps, in order: migrate → seed users → set the simulated clock → activate
// the ruleset → generate the seed's feeds and ground truth → ingest →
// canonicalize → reconcile → verify the audit chain → sync exceptions →
// close-or-hold for every business date → evaluate against ground truth.
//
// The simulated clock is set to the seed's last business date plus eleven
// days at 04:00 UTC, the convention every committed scorecard was produced
// under: far enough past cut-off plus grace that every timing outcome is
// final, so three seeds' scorecards are comparable like for like.
func runDemo(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.String("seed", "a", "seed to run: a, b or c (reads config/generator.seed-<seed>.yaml)")
	actor := fs.String("actor", "priya.ops", "operator running the pipeline (recorded in the audit chain)")
	approver := fs.String("approver", "anita.fin", "approver deciding close-or-hold")
	reset := fs.Bool("reset", false, "truncate every table first — required to run a seed into a database that already holds one")
	if err := fs.Parse(args); err != nil {
		return err
	}
	name := "seed-" + strings.ToLower(*seed)
	genConfig := fmt.Sprintf("config/generator.%s.yaml", name)
	dataDir := "data/" + name
	truthDir := "truth/" + name
	outDir := "reports/eval-" + name

	if _, err := os.Stat(genConfig); err != nil {
		return fmt.Errorf("no generator config for %s: %w", name, err)
	}
	gcfg, err := generator.Load(genConfig)
	if err != nil {
		return err
	}
	if len(gcfg.BusinessDates) == 0 {
		return fmt.Errorf("%s declares no business_dates", genConfig)
	}
	last, err := time.Parse("2006-01-02", gcfg.BusinessDates[len(gcfg.BusinessDates)-1])
	if err != nil {
		return fmt.Errorf("%s: last business date: %w", genConfig, err)
	}
	clockAt := last.AddDate(0, 0, 11).Add(4 * time.Hour).UTC()

	started := time.Now()
	step := func(n int, title string, fn func() error) error {
		fmt.Printf("\n== %d. %s\n", n, title)
		t := time.Now()
		if err := fn(); err != nil {
			return fmt.Errorf("demo step %d (%s): %w", n, title, err)
		}
		fmt.Printf("   … %s\n", time.Since(t).Round(time.Millisecond))
		return nil
	}

	env, err := config.Load()
	if err != nil {
		return err
	}
	fmt.Printf("demo %s → %s (database %s)\n", name, outDir, config.Env{DatabaseURL: env.DatabaseURL}.Redacted().DatabaseURL)

	if *reset {
		if err := step(0, "reset database (--reset)", func() error {
			return resetDatabase(ctx, env.DatabaseURL)
		}); err != nil {
			return err
		}
	} else {
		pool, err := store.Open(ctx, env.DatabaseURL)
		if err != nil {
			return err
		}
		var n int64
		_ = pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='source_record'`).Scan(&n)
		if n > 0 {
			var rows int64
			_ = pool.QueryRow(ctx, `SELECT count(*) FROM source_record`).Scan(&rows)
			if rows > 0 {
				pool.Close()
				return errors.New("the database already holds source records; a seed must run into an empty database — pass --reset to truncate it (this destroys the audit chain), or point DATABASE_URL elsewhere")
			}
		}
		pool.Close()
	}

	steps := []struct {
		title string
		fn    func() error
	}{
		{"migrate", func() error { return runMigrate(ctx, nil) }},
		{"seed the operator directory", func() error { return runUsers(ctx, []string{"seed", "--actor", *actor}) }},
		{"set the simulated clock to " + clockAt.Format(time.RFC3339), func() error {
			return runClock(ctx, []string{"set", "--to", clockAt.Format(time.RFC3339), "--actor", *actor, "--reason", "demo: all timing windows final"})
		}},
		{"activate config/ruleset.baseline.yaml", func() error {
			return runRuleset(ctx, []string{"activate", "--file", "config/ruleset.baseline.yaml", "--actor", *actor})
		}},
		{"generate " + name + " (feeds → " + dataDir + ", ground truth → " + truthDir + ")", func() error {
			m, err := generator.Emit(genConfig, dataDir, truthDir)
			if err != nil {
				return err
			}
			fmt.Printf("   %d instructions, %d source records, config %s\n", m.InstructionCount, m.SourceRecordCount, m.ConfigHash[:12])
			return nil
		}},
		{"ingest " + dataDir, func() error { return runIngest(ctx, []string{"--dir", dataDir, "--actor", *actor}) }},
		{"canonicalize", func() error { return runCanonicalize(ctx, []string{"--actor", *actor}) }},
		{"reconcile", func() error { return runReconcile(ctx, []string{"--actor", *actor}) }},
		{"verify the audit chain", func() error { return runVerify(ctx, []string{"chain"}) }},
		{"sync the exception queue", func() error { return runExceptions(ctx, []string{"sync", "--actor", *actor}) }},
	}
	for _, d := range gcfg.BusinessDates {
		date := d
		steps = append(steps, struct {
			title string
			fn    func() error
		}{"close-or-hold " + date, func() error { return runClose(ctx, []string{"--business-date", date, "--actor", *approver}) }})
	}
	steps = append(steps, struct {
		title string
		fn    func() error
	}{"evaluate against " + truthDir, func() error {
		return runEvaluate(ctx, []string{"--truth", truthDir, "--out", outDir, "--seed", name})
	}})

	for i, s := range steps {
		if err := step(i+1, s.title, s.fn); err != nil {
			return err
		}
	}
	fmt.Printf("\ndemo %s complete in %s — scorecard at %s/scorecard.json; `ctl serve` to browse it\n",
		name, time.Since(started).Round(time.Second), outDir)
	return nil
}

// runDB is the sandbox-only database surface. `ctl db reset` exists so a
// second seed can be run into the same local database; it destroys every
// row including the audit chain, which is why it is not `ctl reset`, why
// it demands an explicit acknowledgement flag, and why it refuses any
// DATABASE_URL that does not point at localhost.
func runDB(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "reset" {
		return errors.New("usage: ctl db reset --i-understand-this-destroys-the-audit-chain")
	}
	fs := flag.NewFlagSet("db reset", flag.ContinueOnError)
	ack := fs.Bool("i-understand-this-destroys-the-audit-chain", false, "required")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if !*ack {
		return errors.New("refusing: pass --i-understand-this-destroys-the-audit-chain (this truncates every table, audit_log included)")
	}
	env, err := config.Load()
	if err != nil {
		return err
	}
	return resetDatabase(ctx, env.DatabaseURL)
}

func resetDatabase(ctx context.Context, databaseURL string) error {
	if !strings.Contains(databaseURL, "@localhost") && !strings.Contains(databaseURL, "@127.0.0.1") {
		return errors.New("refusing to reset a database that is not on localhost")
	}
	pool, err := store.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	rows, err := pool.Query(ctx, `
		SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'public' AND table_type = 'BASE TABLE' AND table_name <> 'schema_migrations'
		ORDER BY table_name`)
	if err != nil {
		return err
	}
	var tables []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			rows.Close()
			return err
		}
		tables = append(tables, t)
	}
	rows.Close()
	if len(tables) == 0 {
		fmt.Println("   nothing to reset: no tables yet")
		return nil
	}
	if _, err := pool.Exec(ctx, `TRUNCATE `+strings.Join(tables, ", ")+` RESTART IDENTITY CASCADE`); err != nil {
		return fmt.Errorf("truncating: %w", err)
	}
	fmt.Printf("   truncated %d tables (audit chain %q included — this database is a sandbox again)\n", len(tables), audit.GlobalChain)
	return nil
}
