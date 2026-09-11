package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"colending/internal/assist"
	"colending/internal/audit"
	"colending/internal/authz"
	"colending/internal/clock"
	"colending/internal/config"
	"colending/internal/httpapi"
	"colending/internal/llm"
	"colending/internal/match"
	"colending/internal/ruleset"
	"colending/internal/store"
)

func runMigrate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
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

	applied, err := store.Migrate(ctx, pool)
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		fmt.Println("schema is up to date")
		return nil
	}
	for _, a := range applied {
		fmt.Printf("applied %s  %s  (%s)\n", a.Name, a.Checksum[:12], a.Duration.Round(time.Millisecond))
	}
	return nil
}

func runUsers(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "seed" {
		return errors.New("usage: ctl users seed [--file config/users.yaml] --actor <user>")
	}

	fs := flag.NewFlagSet("users seed", flag.ContinueOnError)
	file := fs.String("file", "config/users.yaml", "user seed file")
	actor := fs.String("actor", "", "who is performing the seed (recorded in the audit chain)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	// Every state change names a responsible actor. A seed with no actor is an
	// unattributable change to who can approve money movements.
	if *actor == "" {
		return errors.New("--actor is required: the audit chain records who seeded the directory")
	}

	spec, err := authz.LoadUserFile(*file)
	if err != nil {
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

	res, err := authz.Seed(ctx, pool, spec, *actor, time.Now().UTC())
	if err != nil {
		return err
	}
	fmt.Println(res.String())
	for _, u := range res.Created {
		fmt.Printf("  created   %s\n", u)
	}
	for _, u := range res.Updated {
		fmt.Printf("  updated   %s\n", u)
	}
	for _, u := range res.Unchanged {
		fmt.Printf("  unchanged %s\n", u)
	}
	return nil
}

func runRuleset(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "activate" {
		return errors.New("usage: ctl ruleset activate --file <yaml> --actor <user>")
	}

	fs := flag.NewFlagSet("ruleset activate", flag.ContinueOnError)
	file := fs.String("file", "", "ruleset YAML file")
	actor := fs.String("actor", "", "who is activating this ruleset (recorded in the audit chain)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *file == "" {
		return errors.New("--file is required")
	}
	if *actor == "" {
		return errors.New("--actor is required: the audit chain records who activated this ruleset")
	}

	spec, err := ruleset.LoadFile(*file)
	if err != nil {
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

	c := clock.New(pool)
	now, err := c.Now(ctx)
	if err != nil {
		return err
	}

	res, err := ruleset.Activate(ctx, pool, spec, *actor, now)
	if err != nil {
		return err
	}
	fmt.Println(res.String())
	return nil
}

func runClock(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ctl clock set --to <rfc3339> --actor <user> | ctl clock advance --by <duration> --actor <user>")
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
	c := clock.New(pool)

	switch args[0] {
	case "set":
		fs := flag.NewFlagSet("clock set", flag.ContinueOnError)
		to := fs.String("to", "", "RFC3339 timestamp to set the clock to")
		actor := fs.String("actor", "", "who is moving the clock (recorded in the audit chain)")
		reason := fs.String("reason", "", "why the clock is moving")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *to == "" {
			return errors.New("--to is required (RFC3339, e.g. 2026-09-14T00:00:00+05:30)")
		}
		if *actor == "" {
			return errors.New("--actor is required: the audit chain records who moved the clock")
		}
		t, err := time.Parse(time.RFC3339, *to)
		if err != nil {
			return fmt.Errorf("--to %q is not RFC3339: %w", *to, err)
		}
		now, err := c.Set(ctx, t, *actor, *reason)
		if err != nil {
			return err
		}
		fmt.Printf("clock set to %s\n", now.Format(time.RFC3339))
		return nil

	case "advance":
		fs := flag.NewFlagSet("clock advance", flag.ContinueOnError)
		by := fs.String("by", "", "duration to advance, e.g. 24h")
		actor := fs.String("actor", "", "who is advancing the clock (recorded in the audit chain)")
		reason := fs.String("reason", "", "why the clock is advancing")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *by == "" {
			return errors.New("--by is required, e.g. --by 24h")
		}
		if *actor == "" {
			return errors.New("--actor is required: the audit chain records who advanced the clock")
		}
		d, err := time.ParseDuration(*by)
		if err != nil {
			return fmt.Errorf("--by %q is not a duration: %w", *by, err)
		}
		now, err := c.Advance(ctx, d, *actor, *reason)
		if err != nil {
			return err
		}
		fmt.Printf("clock advanced to %s\n", now.Format(time.RFC3339))
		return nil

	default:
		return fmt.Errorf("unknown clock subcommand %q (want set or advance)", args[0])
	}
}

func runVerify(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ctl verify chain | ctl verify full --actor <user>")
	}
	switch args[0] {
	case "chain":
		return runVerifyChain(ctx)
	case "full":
		return runVerifyFull(ctx, args[1:])
	default:
		return fmt.Errorf("unknown verify target %q (want chain or full)", args[0])
	}
}

func runVerifyChain(ctx context.Context) error {
	env, err := config.Load()
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	res, err := audit.Verify(ctx, pool, audit.GlobalChain)
	if err != nil {
		return err
	}
	fmt.Println(res.String())
	if !res.OK {
		return errors.New("audit chain verification failed")
	}
	return nil
}

// runVerifyFull recomputes canonical events and matching from source records
// — via the same pure functions the live system runs — and compares the
// result to the live database's current state, reporting the first canonical
// event where they disagree.
func runVerifyFull(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify full", flag.ContinueOnError)
	actor := fs.String("actor", "", "who is running the verification (recorded in the audit chain)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *actor == "" {
		return errors.New("--actor is required: the audit chain records who verified")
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

	res, err := match.VerifyFull(ctx, pool, rules, ruleVersion, *actor, now)
	if err != nil {
		return err
	}
	fmt.Println(res.String())
	if !res.OK {
		return errors.New("verify full: live state and a fresh recompute disagree")
	}
	return nil
}

func runServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "", "listen address (default HTTP_ADDR, else :8080)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	env, err := config.Load()
	if err != nil {
		return err
	}
	if *addr != "" {
		env.HTTPAddr = *addr
	}
	log := newLogger(env)

	pool, err := store.Open(ctx, env.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	secret, err := sessionSecret(env, log)
	if err != nil {
		return err
	}
	tokens, err := authz.NewTokenIssuer(secret, env.SessionTTL)
	if err != nil {
		return err
	}

	ai := llm.FromEnv(env)
	if ai.Enabled() {
		log.Info("ai assist enabled", "provider", ai.Name(), "model", ai.Model(), "timeout", env.AITimeout.String())
	} else {
		log.Info("ai assist disabled — deterministic mode")
	}

	srv := &http.Server{
		Addr: env.HTTPAddr,
		Handler: httpapi.New(pool, authz.NewPostgresProvider(pool), tokens, log,
			httpapi.WithAssist(assist.New(ai), env.AITimeout)).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	errc := make(chan error, 1)
	go func() {
		log.Info("serving", "addr", env.HTTPAddr, "session_ttl", env.SessionTTL.String())
		fmt.Fprintf(os.Stderr, "\n  Control Tower on http://localhost%s\n\n", env.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		// Drain in-flight requests rather than cutting them off mid-response.
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		log.Info("shutting down")
		return srv.Shutdown(shutdownCtx)
	}
}

// sessionSecret resolves the signing key, generating an ephemeral one when none
// is configured.
//
// There is deliberately no default value. A baked-in signing key would mean
// every deployment that forgot to override it shares a forgeable session, and
// that is a far worse failure than an inconvenient restart.
func sessionSecret(env config.Env, log *slog.Logger) ([]byte, error) {
	if env.SessionSecret != "" {
		if len(env.SessionSecret) < 32 {
			return nil, fmt.Errorf("AUTH_SESSION_SECRET must be at least 32 characters, got %d", len(env.SessionSecret))
		}
		return []byte(env.SessionSecret), nil
	}

	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("generating an ephemeral session secret: %w", err)
	}
	log.Warn("AUTH_SESSION_SECRET is not set; generated an ephemeral key — " +
		"existing sessions will not survive a restart. Set it for anything but local development.")
	return secret, nil
}

func newLogger(env config.Env) *slog.Logger {
	level := slog.LevelInfo
	switch env.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: level}
	if env.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, opts))
}

// short12 renders a rule-version hash the way every report and log line in
// this system does — the first 12 characters — so a reviewer can eyeball
// which ruleset a line ran under without the full 64-character hash crowding
// every line.
func short12(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
