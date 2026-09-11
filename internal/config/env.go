// Package config loads process configuration.
//
// Two distinct things are called "configuration" in this system and they are
// deliberately not the same mechanism:
//
//   - Environment (this file) selects infrastructure: which database, which
//     transport, which model provider. It never influences a financial outcome.
//   - Rulesets (config/ruleset.*.yaml, loaded elsewhere) decide financial
//     outcomes. They are hashed, versioned, and activated with a named actor,
//     because "same inputs, configuration, seed, and rule version produce the
//     same financial result" is a gate control.
//
// If a value can change a rupee, it belongs in a ruleset, not here.
package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// AIProvider names a backend for the optional Phase 2 assistance features.
type AIProvider string

const (
	// AIProviderNull performs no model calls. It is the default, and the full
	// core — ingestion, deterministic reconciliation, queue, close, reporting —
	// must work under it. The test suite runs this way.
	AIProviderNull AIProvider = "null"
	// AIProviderOllama is a local model. Zero cost, no API key: the path a
	// reviewer can run without a paid service.
	AIProviderOllama     AIProvider = "ollama"
	AIProviderOpenRouter AIProvider = "openrouter"
	AIProviderGroq       AIProvider = "groq"
)

// Env is the resolved process environment.
type Env struct {
	DatabaseURL string

	RedisEnabled bool
	RedisURL     string

	AIProvider AIProvider
	AIModel    string
	AIAPIKey   string
	AIBaseURL  string
	AITimeout  time.Duration

	HTTPAddr  string
	LogLevel  string
	LogFormat string

	// SessionSecret signs session tokens. When empty, `ctl serve` generates a
	// random one and warns: sessions then do not survive a restart, which is
	// the correct default for development and unacceptable in production.
	// Never ship a baked-in default here — a known signing key is a forgeable
	// session for every deployment that forgot to override it.
	SessionSecret string
	SessionTTL    time.Duration
}

// AIEnabled reports whether any model call may be attempted. Callers use it to
// render the "AI disabled — deterministic mode" state rather than to guard a
// write: the assistance packages hold no database write handle at all, so the
// read-only property is structural rather than conditional.
func (e Env) AIEnabled() bool { return e.AIProvider != AIProviderNull && e.AIProvider != "" }

// Load resolves configuration from the process environment, after seeding any
// unset variables from .env. Real environment variables always win, so a
// committed .env can never silently override an operator's explicit choice.
func Load() (Env, error) {
	if err := loadDotEnv(findDotEnv()); err != nil {
		return Env{}, err
	}

	e := Env{
		DatabaseURL:   getenv("DATABASE_URL", "postgres://colending:colending@localhost:5432/colending?sslmode=disable"),
		RedisURL:      getenv("REDIS_URL", "redis://localhost:6379/0"),
		AIProvider:    AIProvider(strings.ToLower(getenv("AI_PROVIDER", string(AIProviderNull)))),
		AIModel:       getenv("AI_MODEL", ""),
		AIAPIKey:      getenv("AI_API_KEY", ""),
		AIBaseURL:     getenv("AI_BASE_URL", ""),
		HTTPAddr:      getenv("HTTP_ADDR", ":8080"),
		LogLevel:      strings.ToLower(getenv("LOG_LEVEL", "info")),
		LogFormat:     strings.ToLower(getenv("LOG_FORMAT", "json")),
		SessionSecret: getenv("AUTH_SESSION_SECRET", ""),
	}

	var err error
	if e.RedisEnabled, err = getbool("REDIS_ENABLED", false); err != nil {
		return Env{}, err
	}
	if e.AITimeout, err = getduration("AI_TIMEOUT", 20*time.Second); err != nil {
		return Env{}, err
	}
	if e.SessionTTL, err = getduration("AUTH_SESSION_TTL", 8*time.Hour); err != nil {
		return Env{}, err
	}
	return e, e.Validate()
}

// Validate rejects a configuration that would fail later in a confusing place.
func (e Env) Validate() error {
	switch e.AIProvider {
	case AIProviderNull, AIProviderOllama, AIProviderOpenRouter, AIProviderGroq:
	default:
		return fmt.Errorf("config: AI_PROVIDER %q is not one of null, ollama, openrouter, groq", e.AIProvider)
	}
	// A hosted provider without a key fails at the first call, deep inside an
	// exception detail request. Catch it at startup instead.
	if (e.AIProvider == AIProviderOpenRouter || e.AIProvider == AIProviderGroq) && e.AIAPIKey == "" {
		return fmt.Errorf("config: AI_PROVIDER=%s requires AI_API_KEY (or set AI_PROVIDER=null)", e.AIProvider)
	}
	if e.DatabaseURL == "" {
		return fmt.Errorf("config: DATABASE_URL is required")
	}
	switch e.LogFormat {
	case "json", "text":
	default:
		return fmt.Errorf("config: LOG_FORMAT %q is not one of json, text", e.LogFormat)
	}
	return nil
}

// Redacted returns a copy safe to log or embed in a run record.
func (e Env) Redacted() Env {
	if e.AIAPIKey != "" {
		e.AIAPIKey = "[redacted]"
	}
	e.DatabaseURL = redactURLPassword(e.DatabaseURL)
	e.RedisURL = redactURLPassword(e.RedisURL)
	return e
}

func redactURLPassword(raw string) string {
	at := strings.LastIndex(raw, "@")
	if at < 0 {
		return raw
	}
	scheme := strings.Index(raw, "://")
	if scheme < 0 || scheme+3 >= at {
		return raw
	}
	creds := raw[scheme+3 : at]
	colon := strings.Index(creds, ":")
	if colon < 0 {
		return raw
	}
	return raw[:scheme+3] + creds[:colon] + ":[redacted]" + raw[at:]
}

// Path resolves a repository-relative path (config/priority.yaml,
// reports/run-metrics.json) against the module root, found by walking up
// from the working directory to go.mod — the same walk findDotEnv does, for
// the same reason: `ctl` is usefully runnable from a subdirectory, tests run
// with their package directory as the working directory, and a config file
// that is only found from one directory is a config file that will be
// missed under pressure. If no go.mod is found the path is returned as
// given, so a deployed binary outside the repository still reads relative
// to wherever it was started.
func Path(rel string) string {
	if filepath.IsAbs(rel) {
		return rel
	}
	dir, err := os.Getwd()
	if err != nil {
		return rel
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, rel)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return rel
		}
		dir = parent
	}
}

// findDotEnv locates .env by walking up from the working directory, stopping
// at the module root.
//
// It walks rather than looking only in the working directory because tests
// run with their package directory as the working directory, and `ctl` is
// usefully runnable from a subdirectory. The walk is bounded by go.mod so it
// can never reach outside the repository and pick up an unrelated file: a
// stray .env from a parent directory silently redirecting DATABASE_URL is
// precisely the sort of ambient state this system is built to avoid.
func findDotEnv() string {
	dir, err := os.Getwd()
	if err != nil {
		return ".env"
	}
	for {
		candidate := filepath.Join(dir, ".env")
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return candidate // module root reached; a missing file is not an error
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ".env"
		}
		dir = parent
	}
}

// loadDotEnv seeds unset variables from a dotenv file. A missing file is not an
// error: the documented path is docker compose plus defaults, with .env only as
// a local override.
func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("config: opening %s: %w", path, err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		text = strings.TrimPrefix(text, "export ")
		key, val, ok := strings.Cut(text, "=")
		if !ok {
			return fmt.Errorf("config: %s:%d: expected KEY=VALUE", path, line)
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		// Strip one matching pair of surrounding quotes.
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
			val = val[1 : len(val)-1]
		}
		if _, set := os.LookupEnv(key); set {
			continue // a real environment variable always wins
		}
		if err := os.Setenv(key, val); err != nil {
			return fmt.Errorf("config: setting %s: %w", key, err)
		}
	}
	return sc.Err()
}

func getenv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func getbool(key string, def bool) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("config: %s=%q is not a boolean", key, v)
	}
	return b, nil
}

func getduration(key string, def time.Duration) (time.Duration, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("config: %s=%q is not a duration (e.g. 20s, 1m)", key, v)
	}
	return d, nil
}
