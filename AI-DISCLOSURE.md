# AI disclosure

Brief §10 asks that any use of a hosted model be disclosed as an external
dependency, and that AI-assisted output be separated from deterministic
output everywhere it appears. This file is that disclosure, in full.

## Where a model is used in the product

Exactly two places, both in `internal/assist`, both **Phase 2, optional,
and read-only with respect to financial state**:

| Job | Input the model sees | Output | Where it appears |
|---|---|---|---|
| Root-cause narration | One exception, minimised: classification, partner code, amount as a string, business date, age in hours, status, the engine's own cause/confidence/next action, which member *types* are present and how many. **Never** a raw record, a source line, an evidence blob, a customer surrogate, or a member id. | `summary`, `likely_cause`, `suggested_action`, `confidence` | Exception detail panel → "AI-assisted narration"; `GET /api/exceptions/{id}/narrative` |
| Exception clustering | The open queue, minimised: id, classification, partner, business date, amount string, engine cause/confidence per row. Capped at 150 rows; larger queues are clustered deterministically. | Themes, each with a rationale and the ids it groups | Exception queue → "Themes across open exceptions"; `GET /api/exceptions/clusters` |

Nowhere else. No model touches ingestion, canonicalisation, matching (level
4's scorer is a logistic regression with weights in the ruleset — not a
language model — see `docs/DECISION-LOG.md`), the control equation, the
exception queue's own classification, priority, or close.

## What the model cannot do

- **Write anything.** `internal/llm` and `internal/assist` hold no database
  handle and import nothing that does — not pgx, not `internal/store`, not
  `internal/audit`, not any package with a write path. This is checked by
  `TestNoDatabaseDependency`, which asks `go list -deps` for the real
  transitive graph, so it cannot be bypassed by an indirect import.
- **Reach a screen unvalidated.** Every reply is parsed into a typed struct
  with unknown fields refused, required fields checked, free text capped at
  600 characters, `confidence` clamped to `[0,1]`, then passed through
  deterministic policy gates: a narration that recommends editing, deleting
  or altering a source record is refused; a cluster that names an exception
  it was not shown, or the same one twice, is refused. Any failure yields
  the deterministic fallback — the engine's own recorded cause and next
  action, or the `(partner, classification)` grouping — labelled
  `source: fallback` with the reason, and counted in `/metrics` as
  `colending_ai_failures_total{kind="transport"|"schema"|"policy"}`.
- **Hide its provenance.** Every AI result carries `source`
  (`model` / `fallback` / `disabled`), `provider`, `model`, and
  `latency_ms`; narration also carries `confidence`. The UI shows all of it
  beside the result.

## Providers, and which one was actually used

`AI_PROVIDER` selects a backend behind one `llm.Provider` interface. It is
environment, not a rule: it can change what commentary appears beside an
exception; it cannot change a rupee.

| `AI_PROVIDER` | Backend | Default `AI_MODEL` | Cost | Key |
|---|---|---|---|---|
| `null` | none — **the default** | — | none | none |
| `ollama` | local Ollama at `http://localhost:11434/v1` | `llama3.2` | none | none |
| `openrouter` | hosted, `https://openrouter.ai/api/v1` | `meta-llama/llama-3.3-70b-instruct:free` | free tier | `AI_API_KEY` required |
| `groq` | hosted, `https://api.groq.com/openai/v1` | `llama-3.3-70b-versatile` | free tier | `AI_API_KEY` required |

All three real backends are the same OpenAI-compatible chat-completions
client (`internal/llm.OpenAICompatible`), called at temperature 0 with a
JSON response format requested; only the base URL, credential and model name
differ. A reviewer without any key gets the `null` path, in which every AI
surface answers "AI disabled — deterministic mode" and the full core is
unaffected. `go test ./...` runs that way.

**What was verified during this build.** The ollama path was exercised end
to end on the development machine with `llama3.2` (Ollama's tag for
Llama 3.2 3B instruct, quantised, running on CPU) via
`AI_PROVIDER=ollama go test -run TestLiveProviderFromEnv -v ./internal/assist`:
both jobs returned schema-valid output that passed every gate on the first
attempt, at 66 s and 39 s respectively. On CPU this model needs
`AI_TIMEOUT` raised from the 20 s default (e.g. `AI_TIMEOUT=120s`); below
that it falls back cleanly and the fallback is counted. The hosted paths
share the same client and were tested against a fake HTTP server
(`TestOpenAICompatibleClientAgainstFakeServer`), including an HTTP 429
falling back. **No hosted provider key was used in this build's test
suite;** if the demo video shows a hosted provider, the README's AI section
names it.

**Temperature 0 is not determinism.** A hosted model gives no
reproducibility guarantee, and a local one only a weak one across versions.
That is why the product never depends on a model answering the same way
twice: the answer is commentary, validated, beside a deterministic cause
that is the same on every run.

## What the model did not generate

Every number on every screen — amounts, counts, states, match levels,
priorities, close decisions, scorecards — is produced by deterministic code
with no model in the path. Every exception's `cause`, `cause_confidence`,
`next_action` and `escalation_path` are written by `internal/exception` from
recorded facts; the model may narrate them and may not change them. The
level-4 probable-match scores are a logistic regression trained on Seed A's
own linkage (`internal/match/level4train.go`), not a language model.

## Development tooling

The code, tests and documentation in this repository were written with the
assistance of Claude Code (Anthropic) used as a coding assistant, under the
author's direction and review. This is a statement about how the software
was built, not about what it does: nothing in the running product depends on
that tool, and no model is involved in any financial computation.
