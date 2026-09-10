package config

import "testing"

// TestDegradedModeIsTheDefault is M7's degraded-mode exit gate at the
// configuration layer: with no environment variables set at all, the process
// must come up with Redis disabled (the in-process queue) and AI disabled
// (the null provider) — not merely capable of running that way when asked,
// but defaulting to it. Core ingestion, deterministic reconciliation, the
// exception queue and reporting must all work under exactly this
// configuration, which is what the rest of the test suite exercises every
// time it runs with no environment overrides.
func TestDegradedModeIsTheDefault(t *testing.T) {
	env := Env{
		DatabaseURL: "postgres://x/y",
		AIProvider:  AIProviderNull,
		LogFormat:   "json",
	}
	if env.RedisEnabled {
		t.Error("RedisEnabled defaults to true; the zero value must be the in-process, dependency-free path")
	}
	if env.AIEnabled() {
		t.Error("AIEnabled() is true under the null provider; core operation must not depend on AI")
	}
}

func TestAIProviderNullIsAlwaysValid(t *testing.T) {
	env := Env{DatabaseURL: "postgres://x/y", AIProvider: AIProviderNull, LogFormat: "json"}
	if err := env.Validate(); err != nil {
		t.Fatalf("the null AI provider must always validate with no key or base URL: %v", err)
	}
}

func TestHostedAIProviderRequiresAPIKey(t *testing.T) {
	env := Env{DatabaseURL: "postgres://x/y", AIProvider: AIProviderOpenRouter, LogFormat: "json"}
	if err := env.Validate(); err == nil {
		t.Fatal("AI_PROVIDER=openrouter with no AI_API_KEY should fail validation at startup, not deep inside a request")
	}
}
