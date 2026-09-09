# Build Phases — Co-lending Control Tower

Execution plan for the Vivriti individual case study, reconciled against the
actual brief (`Vivriti Next - Case Study.pdf`, 13pp) rather than a summary of it.

**Terminology.** The brief owns the words *Phase 1* and *Phase 2*; they mean the
mandatory gate and the optional stretch. To avoid collision, this document uses
**milestones M0–M14**. Every milestone states which brief phase its output
belongs to.

---

## 0. Decisions locked for this build

| Axis | Decision |
|---|---|
| Scope | Everything. Phase 1 gate **plus** all Phase 2 work: design note, probable matching, AI narration, exception clustering, prioritisation model, partner trends |
| Timelines | Ignored. The brief's "12–16 hours / 7 calendar days" is not a constraint on this plan; milestones are ordered by dependency and gated by verifiable exit criteria, not by calendar |
| Postgres | Docker only. `docker compose up -d`. `DATABASE_URL` stays a plain env var so a reviewer with native Postgres also works, but that path is not claimed or tested |
| Task runner | `go run ./cmd/ctl <sub>`. **No Makefile** — `make` is absent on this machine, and requiring it adds an undocumented prerequisite to the clean-environment gate |
| LLM | Hosted API (OpenRouter / Groq) behind an `LLMProvider` interface, with `ollama` and `null` implementations alongside. See delta D12 |
| Seeds | Seed A (tune) → freeze → Seed B (fresh eval) → **Seed C held out until submission day** |
| Business dates | Anchored near submission, but **absolute in config**. See delta D13 |
| Repo | Public Git repo. Demo video on Google Drive, link in README |
| Brief PDF | Gitignored. It is stamped "Confidential — shared only for assessment purposes" and this repo is public |

---

## 1. What reading the brief changed

Thirteen deltas against the original build plan. D2, D3, D6 and D12 are the ones
that would have cost real marks.

### D1 — There is a numeric rubric: **≥ 45/60, and no automatic gate failure**

Brief §1: *"Phase 1 requires at least 45/60 and no automatic gate failure."*
The score decomposes plausibly across the 11 gate-pass controls (§8) and the
11 measures (§9). Every milestone below carries a traceability line so nothing on
those two lists is orphaned. §13 also states plainly that *any* automatic gate
failure overrides the numeric score — so the exit gate on M5 is non-negotiable,
and nothing built later may weaken it.

### D2 — Observability is a **Phase 1** gate capability, and the plan had none

Brief §3, Engineering quality: *"Provide idempotent reruns, automated tests,
**clear observability**, and safe dependency failure."*

The original plan covers idempotency, tests and dependency failure in depth, and
has zero lines on observability. That is a gate capability sitting at nil.
→ new milestone **M7**.

### D3 — "Monitoring, rollout and rollback" are tagged **[Phase 1]** in the final checklist

Brief §13: *"[Phase 1] Monitoring, rollout and rollback are addressed."*

The original plan puts rollout and rollback only in `docs/PHASE2-SCALE.md`, so a
reviewer walking the Phase 1 checklist will not find them. → a Phase 1
`docs/OPERATIONS.md` in M7, with the scale-specific treatment staying in
`PHASE2-SCALE.md`.

### D4 — A Phase 1 **architecture diagram** is an explicit deliverable

Brief §10, submission format: *"Architecture | Phase 1 diagram plus Phase 2 scale
design."* `ARCHITECTURE.md` prose is not a diagram. → M10 ships two committed
diagrams as source (Mermaid, so they diff), rendered in the README.

### D5 — The canonical model requires **five** state dimensions

Brief §5: *"ingestion, validation, matching, reconciliation, and exception
state."*

The single authoritative `recon_state` column remains the better engineering
choice — it is what makes dual-bucket occupancy physically impossible and control
totals structurally enforced rather than query-asserted. Keep it. But the five
states do all exist, spread across tables, and that mapping must be written down
explicitly or a reviewer ticking the list marks it missing:

| Brief state | Where it lives |
|---|---|
| ingestion | `source_record.ingest_status` |
| validation | `quarantine` row present/absent + `reason_code` |
| matching | `match_member` / `match_group.level`, or `match_proposal` |
| reconciliation | `canonical_event.recon_state` — **authoritative for control totals** |
| exception | `exception.status` |

State in `ARCHITECTURE.md` *why* there is one authoritative column rather than
five mutable ones. That is an SDE2 answer; five mutable columns is a junior one.

### D6 — Per-source **required field lists** are a contract obligation the partner matrix does not cover

Brief §5 enumerates exact required fields per source. The original plan's partner
matrix describes *format* variance (CSV vs JSONL, paise vs rupees) but never
asserts field coverage. Both are needed.

| Source | Required by brief §5 |
|---|---|
| Originator | instruction ID, loan reference, partner, instruction date/time, amount, currency, status, batch, **received time** |
| LMS | booking ID, **internal loan ID**, **partner loan reference**, booking date/time, booked amount, currency, status, batch |
| Bank / settlement | transaction reference, **linked instruction reference where present**, value date/time, debit amount, status, **reversal reference**, batch |

Bolded fields are the ones easy to omit. → a field-coverage table in
`docs/CONTRACTS.md`, a generator test asserting every emitted record carries every
required field for its source (M2), and a parser that quarantines on absence (M3).

### D7 — `customer_surrogate` is required in canonical but no source is required to supply it

Brief §5 requires a customer surrogate ID in the canonical model; none of the
three source contracts requires one. A genuine ambiguity, and the brief's
clarification policy says to state an assumption and make it configurable.
→ derive it deterministically, `base32(sha256(partner_code ‖ customer_key))`,
document it in `ASSUMPTIONS.md`, make the derivation inputs config.

### D8 — Privacy asks for **masking**, which the plan does not mention

Brief §8: *"Use only synthetic data; minimise and mask any fields presented as
sensitive."* Synthetic data satisfies the first half only. → mask
`customer_surrogate` in the UI by default (`abc1…9fz`), reveal behind an audited
action. Cheap, and it demonstrates the control rather than arguing it is moot.

### D9 — The Phase 2 performance measure needs instrumentation nothing currently collects

Brief §9: *"Phase 2 — Performance and cost | Dataset size, run time, **peak
memory**, and test environment."* → capture a `runtime.MemStats` high-water mark,
wall time per stage, row counts, and a test-environment fingerprint into a
`run_metrics` table plus `reports/run-metrics.json`. Built in M7, consumed by the
scorecard in M8.

### D10 — The close equation's canonical form has an explicit **reversal** term

Brief §6: *"Opening position + valid movements − reversals = closing position"*,
with an express escape hatch: *"If your selected scope does not use balances,
define an equivalent count-and-value control…"*

The count-and-value control is the right choice here — the scope is
instruction-level, not balance-level — and it is explicitly permitted. Two
obligations follow:

1. The README must **state that the alternative was selected, and why**, rather
   than silently presenting a different equation.
2. Reversals must appear as their own visible term. Folding them invisibly into
   the canonical count reads as dodging the reversal case:

   ```
   ingested = quarantined + matched + pending + unresolved + resolved
   of which reversals: <count> · <INR>    net effect on matched value: <INR>
   unaccounted = ₹0.00
   ```

§6 also says *"for every batch **and relevant source**"* — the assertion is
two-dimensional, per `(source_system, batch_id)`. The original plan already does
this. Keep it, and show both dimensions in the UI, not just the roll-up.

### D11 — The anomaly classes are phase-tagged in the brief, and the tagging matches

Brief §4 tags six classes Phase 1 (missing, duplicate, amount mismatch, status
mismatch, timing difference, composite match) and four Phase 2 (reference
mismatch, orphan reversal, schema drift/breach, control-total mismatch). The
original plan's tagging is identical — no change needed. Since this build does
everything, generate all ten, but tag each generated anomaly with its brief phase
**in the ground truth**, so the scorecard keeps Phase 1 and Phase 2 results
separable. The fairness rule in §4 and the reporting rule in §9 both demand that
separation.

### D12 — "Without paid services" collides with hosted model APIs

Brief §5: data must be generatable and ingestible *"locally without paid
services."* Brief §12 separately permits *"hosted or local models"* for AI, with
disclosure. Both are true at once, so the resolution is architectural rather than
a choice:

- `LLMProvider` interface, four implementations: `openrouter`, `groq`, `ollama`,
  `null`.
- `null` is the **default**. No API key configured ⇒ the entire product works,
  with AI panels reading "AI disabled — deterministic mode".
- `ollama` is kept and documented so a reviewer can run the AI features at zero
  cost on their own machine. This is the line that removes the paid-service
  objection completely, and it costs one extra implementation of a two-method
  interface.
- `openrouter` / `groq` are what the demo video uses, disclosed in
  `AI-DISCLOSURE.md` as an external dependency with the exact model ID.

The gate control is *"Core ingestion, deterministic reconciliation, queue, and
reporting work without AI"* — so the acceptance test is the whole suite passing
with `AI_PROVIDER=null`, which is also the CI default.

### D13 — Business dates must be **absolute** in config, never relative to "today"

Requested: dates near submission. The trap: if the generator derives business
dates from the current date, then *"a documented seed regenerates the same feeds
and ground truth"* breaks the moment a reviewer runs it on a different day. That
is an automatic gate failure — *"We cannot reproduce the dataset, result, or
reported metrics."*

→ `generator.seed-a.yaml` carries literal dates:

```yaml
business_dates: ["2026-09-14", "2026-09-15", "2026-09-16"]
cutoff_local: "18:00"
timezone: Asia/Kolkata
```

Set them once, near submission, and never derive them. A test asserts the
generator reads no wall clock — `time.Now` appears nowhere under
`internal/generator`.

---

## 2. Milestone map

```
Stage A — Foundation        M0  Bootstrap
                            M1  Spine: clock, ruleset registry, audit chain

Stage B — Gate core         M2  Generator + ground truth
                            M3  Ingestion contracts + quarantine
                            M4  Canonical model + lineage
                        ►►► M5  Deterministic matching + state + control totals   ◄◄ THE GATE
                            M6  Exceptions, ownership, close, auth, SoD
                            M7  Observability, failure isolation, degraded mode
                            M8  Evaluation harness → freeze Seed A → Seed B

Stage C — Gate surface      M9  Frontend

Stage D — Stretch           M10 Phase 2 design note + architecture diagrams
                            M11 Probable matching (level 4)
                            M12 AI assist: narration + clustering
                            M13 Prioritisation model + partner trends

Stage E — Proof             M14 Seed C cold run, honesty pass, demo, submission
```

Ordering rule: **nothing in Stage D starts until Stage B is fully green.** The
gate principle in §9 of the brief is explicit that a Phase 1 false match or
unexplained value is worse than an incomplete Phase 2 feature, and §13 says Phase
2 cannot rescue an unsafe core.

---

## Stage A — Foundation

### M0 — Bootstrap

*Brief phase: infrastructure for both.*

**Goal.** A clean clone can start a database and run the binary.

**Work**
- `go mod init`, package skeleton per the repo layout.
- `docker-compose.yml`: `postgres:16` and `redis:7`, both with pinned tags,
  healthchecks, and a named volume.
- `cmd/ctl` subcommand dispatcher on stdlib `flag`. No CLI framework — a
  dependency here buys nothing and adds licence/audit surface to disclose.
- `cmd/gen` skeleton.
- Config loading: YAML via `gopkg.in/yaml.v3`, env override, `.env.example`
  committed.
- `go run ./cmd/ctl demo` as the one-command flow the brief asks for
  (§10: *"One-command or clearly scripted…"*).
- `.gitignore` already excludes the confidential PDF, `data/`, `truth/`,
  `reports/`, `.env`. It deliberately does **not** exclude `web/dist`.

**Exit gate**
- `docker compose up -d` → both services healthy.
- `go vet ./...` clean, `go build ./...` clean.
- `go run ./cmd/ctl version` prints version + git SHA + build time.
- First commit exists, and `git status` does not list the PDF.

**Traps**
- `web/dist` must be committed, or `go build` fails on a clean clone because
  `embed.FS` has nothing to embed. Decide this now, not in M9.
- Pin image tags. `postgres:latest` breaks reproducibility six months from now.

---

### M1 — Spine: simulated clock, ruleset registry, audit chain

*Brief phase: 1. Satisfies §8 Auditability, Determinism, and part of Idempotency.*

Everything downstream writes to the audit chain, so the chain exists first.

**Work**
- Migration runner: numbered forward-only SQL, embedded via `embed.FS`,
  `schema_migrations` table, advisory-locked so concurrent runs cannot race.
- `sim_clock` single-row table; `ctl clock set|advance`; a `clock.Clock`
  interface that is the *only* way any package reads time.
- Ruleset registry: YAML → canonical JSON (sorted keys, no whitespace) → SHA-256;
  `ctl ruleset activate`; the partial unique index enforcing exactly one active
  ruleset.
- Audit chain: single serialised write path, advisory lock on `chain_id`, genesis
  row with 64 zeroes, `ctl verify chain` reporting the first break by `seq`.

**Exit gate**
- `ctl migrate` run twice → second is a no-op, no error.
- `ctl ruleset activate` with an unchanged file → same `config_hash`, refused or
  no-op, audited either way.
- Tamper test: `UPDATE audit_log SET reason=…` on a middle row → `verify chain`
  reports that exact `seq`.
- Concurrency test: 50 goroutines writing audit rows → one valid chain, no gaps.
- Grep test: `time.Now` does not appear outside `internal/clock` and `cmd/`.

**Traps**
- **YAML 1.1 sexagesimal.** Unquoted `18:00` can parse as the integer 1080 in
  YAML 1.1 parsers. Always quote time-like scalars, and add a config test that
  asserts `daily_cutoff == "18:00"` as a string.
- Canonical JSON must normalise number formatting, or the hash drifts between
  machines. Marshal through a canonicalising encoder, never `fmt.Sprintf`.
- The chain hash must cover every column except `hash` itself. If you forget
  `run_id` or `rule_version`, tampering with those is undetectable — which is
  exactly the tampering an auditor would care about.

---

## Stage B — Gate core

### M2 — Generator + ground truth

*Brief phase: 1. Satisfies §4 in full.*

**Work**
- `math/rand/v2` PCG with **one derived stream per concern**
  (`population`, `timing`, `anomaly`, `amounts`, `decoy`). Non-negotiable: a
  shared stream means changing one anomaly rate reshuffles the population, and
  the live evaluation question *"increase one anomaly rate and explain the
  resulting metrics"* becomes unanswerable.
- Population: ≥ 1,000 unique disbursement instructions, ≥ 3 partners, ≥ 3
  business days, ≥ 5,000 total source records.
- `business_event_id = base32(sha256(partner ‖ partner_loan_ref ‖ event_type ‖ business_date))[:20]`,
  computed independently by generator and by the ingest path.
- Three partner emitters honouring both the format matrix **and** the D6 field
  lists.
- Ten anomaly injectors, config-driven rates, fixed application order, each
  tagged with its brief phase in ground truth (D11).
- Composite generation, three shapes: referenced split, **unreferenced split**,
  many-to-one net settlement.
- **Decoy sum-matches** — unrelated instructions, same partner, same value date,
  amounts summing to an unrelated bank debit, labelled *not related* in truth.
  Build this now, not later; it is what forces corroboration into M5's composite
  matcher and it is the answer to *"explain the most damaging false match."*
- Ground truth to an isolated directory, plus `manifest.json` (seed, generator
  version, config hash, counts).
- `quality-report.json`: row counts per source, unique business events, anomaly
  counts by class, source totals in INR, seed, generator version, per-partner
  breakdown.

**Exit gate** — all as tests, not eyeballs
- Same seed twice → identical SHA-256 per emitted file.
- Change one anomaly rate → population identical (stream isolation).
- Every split's legs sum **exactly** to the parent, for every split.
- Volume assertions: ≥1,000 / ≥5,000 / ≥3 / ≥3 / ≥5%.
- All ten anomaly classes present with count > 0.
- Every emitted record carries every D6-required field for its source.
- `business_event_id` derived by generator == derived by the ingest deriver.
- Anti-leakage: no anomaly-class token appears in any narration, ID or filename;
  IDs are ULIDs with no ordering or partner tell.
- Grep test: no reference to the truth path config key outside
  `internal/evaluate`.
- Grep test: no `time.Now` under `internal/generator` (D13).

**Traps**
- Map iteration order. Sort before every emit, every time.
- Split remainder: floor n−1 legs to 2dp, remainder to the last leg, so the sum
  is exact by construction rather than by luck.
- Decoy rate needs to be low enough to be realistic and high enough to appear in
  every seed. Assert `decoy_count > 0` in the exit tests, or Seed C may contain
  none and the headline metric becomes vacuous.

---

### M3 — Ingestion contracts + quarantine + control totals

*Brief phase: 1. Satisfies §3 Ingestion contract, §8 Failure isolation,
Idempotency, Source immutability.*

**Work**
- Per-partner parsers and validators driven by `config/partners.yaml`.
- `source_record` written immutable; no `UPDATE` grant for the app role.
- Quarantine with reason codes; never discard, always keep evidence.
- Transport idempotency on `sha256(raw file bytes)`.
- Control-total capture: declared vs computed, per batch.
- Batch seal. Reconcile refuses to start on an unsealed batch.
- Redis Stream ingestion with a single draining consumer;
  `REDIS_ENABLED=false` swaps in an in-process channel on the same code path.

**Exit gate**
- Golden canonical output per partner format, committed as hashes.
- Malformed row quarantined; **valid rows in the same batch still land**.
- Duplicate file → zero new `source_record` rows, an audit row written, and
  **not** an exception.
- Duplicate *business event* → an exception, never a silent drop. (These two
  bullets are the two halves of §8 Idempotency and they must behave differently.)
- P002 epoch-millis and P003 naive-local timestamps both land on the correct IST
  business date across the 18:00 boundary.
- Truncated file → quarantined, prior results intact.
- P003's absent trailer is recorded as *not assertable*, not as *balanced*.

**Traps**
- **P003 declaring no totals must not silently pass the control-total check.**
  Model it as `declared_count IS NULL` plus a `control_total_assertable` boolean
  in the report, and name it in the README as a contract gap you identified —
  the brief rewards honest limitations and this one is genuinely interesting.
- The cut-off boundary bug is real: `2026-09-15 18:04 IST` arrives from P002 as
  epoch millis. Parse as UTC and you file it on the wrong business date. Pin it
  with a test at `17:59`, `18:00`, `18:01` local for all three partners.
- Three layers of idempotency, three distinct keys. Conflating them is the
  classic failure and one branch of it is an automatic gate failure.

---

### M4 — Canonical model + lineage

*Brief phase: 1. Satisfies §5 in full.*

**Work**
- Normalisation to the canonical event; `payload_hash`; `raw_location` as
  `file:line`, retrievable.
- Amount normalisation across rupee-decimal-string, paise-integer and float-2dp
  into `numeric(18,2)`, half-even.
- Status normalisation across three vocabularies into
  `SUCCESS | PENDING | FAILED | REVERSED`, preserving `source_status` verbatim.
- `customer_surrogate` derivation per D7.
- The five-state mapping from D5, written into `ARCHITECTURE.md`.

**Exit gate**
- Golden canonical rows per source.
- The same logical amount expressed in all three partner representations
  normalises to a bit-identical `numeric`.
- Lineage round-trip: from any canonical row, retrieve the untouched source line.
- Null conventions (`""`, `null`, `"NA"`) all normalise to SQL `NULL`, and
  `"NA"` as a *legitimate* value is not silently nulled where it matters.

**Traps**
- **Never parse P003's float amount through `float64`.** Read the raw token as a
  string and parse it as a decimal. `float64` will hand you `125000.00000000001`
  and your control totals will drift by paise — which is precisely the class of
  bug this whole exercise is testing for.
- `numeric(18,2)` in Postgres via Go: use a decimal type end to end, not
  `float64` in the struct. One `float64` field anywhere in the amount path
  invalidates every control total.

---

### M5 — Deterministic matching L1–L3, state machine, control totals ►► THE GATE ◄◄

*Brief phase: 1. Satisfies §6 levels 1/2/3/5, the §6 close equation, §8 Financial
integrity, Determinism, Reproducible totals.*

**Stop everything else until this is green.**

**Work**
- Level 1 exact: stable identifiers, compatible event types, currency, amount at
  2dp half-even, same reconciliation window. Evidence records every compared
  field and both values.
- Level 2 composite: candidates partitioned by `(partner, business_date ± window)`,
  subset-sum bounded by `max_fan_out`. **Arithmetic sum is necessary but not
  sufficient** — accept only with a corroborating signal (a leg carries the
  instruction ref; or the LMS booking count equals the leg count; or fan-out is
  within the partner's configured historical maximum *and* all legs fall inside a
  tighter window). Sum-only candidates become **unresolved with a
  `POSSIBLE_COMPOSITE` hint**.
- Level 3 timing: absent from a source but inside cut-off + grace against the
  simulated clock ⇒ `pending` with a stored `expires_at`. Not an exception yet.
- Level 5 unresolved: the fallback, carrying a **why-declined trace** per level.
  That trace is the difference between an exception queue and a black box, and it
  is what makes the demo's refusal beat land.
- State machine, every transition writing an `audit_log` row **in the same
  transaction**. No transition, no state change.
- Control totals, three enforcement layers: structural (single `recon_state` +
  `one_accepted_match_per_event`), assertion (post-run equation, loud failure
  with offending batch and delta), ledger fold (totals recomputed from
  `audit_log` independently of `canonical_event`).
- `ctl verify full --business-date D`: snapshot state hash → recompute from zero
  in a scratch schema → assert identical → report first divergent
  `canonical_id`.

**Exit gate** — every one of these, on every seed
- Control equation balances in **count and INR**, per `(source_system, batch_id)`,
  after every scenario in the suite. `unaccounted == 0` exactly.
- Reversal term surfaces separately (D10).
- Ledger fold over `audit_log` == `canonical_event` table state.
- `verify full` == incremental.
- **The decoy sum-match is not matched**, and lands unresolved with the hint.
- Fan-out above `max_fan_out` is never attempted.
- Property test: no canonical event belongs to two accepted match groups.
- Timing item is `pending` before expiry, `unresolved` after `clock advance`, and
  the transition is in the chain.
- Rerun of a sealed batch → identical state hash, zero new business effect.

**Traps**
- Subset-sum will explode if partitioning is wrong. Partition first, bound
  second, and assert candidate-set size in a test so a config change cannot
  quietly make it quadratic.
- The `one_accepted_match_per_event` unique index is the single most important
  line of SQL in the build. It converts "we do not create false double-matches"
  from a claim into a database constraint.
- Ordering must come from `ORDER BY business_date, source_system, source_record_id`
  and nothing else. If a queue, a map, or a goroutine schedule can change an
  outcome, that is an automatic gate failure.

---

### M6 — Exceptions, ownership, SLA, close policy, auth, SoD

*Brief phase: 1. Satisfies §7 exception record, §7 ownership + close policy,
§8 Access control + Segregation of duties.*

**Work**
- Exception record carrying **every** field from brief §7: unique ID and
  classification; affected source records, business event, partner, INR value;
  detected time, age, priority, SLA clock; evidence and the rule/model that
  produced it; likely cause labelled `confirmed` or `inferred`; owner,
  recommended next action, escalation path; **comments / attachments or evidence
  references**; complete status and override history.
- `config/ownership.yaml` reproducing the brief's §7 ownership table verbatim —
  including *"Control-total mismatch → Finance; close remains blocked."*
- Close policy from `close-policy.yaml`; blocking list with records and INR.
- Override with approver distinct from operator above the configured exposure;
  `self_approval_permitted: false` enforced at the handler.
- Auth: `users.yaml`, argon2id, JWT, roles `operator | approver | auditor`,
  behind an `AuthProvider` interface.

**Exit gate**
- Threshold table tests: at, above, below each threshold.
- Control-total break → **non-overridable** HOLD.
- Override below threshold needs no approver; above threshold requires one.
- Self-approval refused, **and the refused attempt is audited**.
- Same inputs → same `run_id` → provable no-op rerun.
- A test asserting every §7 required field is non-null on a generated exception.

**Traps**
- The plan had no comments/attachments table. Brief §7 requires it. Add
  `exception_comment` now rather than discovering it in the checklist pass.
- `cause_confidence` must be honestly assigned. Anything the engine inferred
  rather than proved is `inferred`, even when you are confident. The brief asks
  for this label specifically, and over-claiming `confirmed` is the kind of thing
  a live interrogation finds.

---

### M7 — Observability, failure isolation, degraded mode  *(new — delta D2/D3/D9)*

*Brief phase: 1. Satisfies §3 Engineering quality (observability), §8 Degraded
mode + Failure isolation, §13 monitoring/rollout/rollback, and feeds the §9
performance measure.*

**Work**
- Structured logging via `log/slog`, JSON handler, with `run_id`, `batch_id`,
  `rule_version` and `business_date` on every line in a run.
- `run_metrics` table + `reports/run-metrics.json`: wall time per stage, rows
  processed, rows/sec, `runtime.MemStats` high-water mark, dataset size, Go
  version, OS/arch, CPU count (D9).
- `/healthz`, `/readyz`, `/metrics` (Prometheus text format, hand-rolled — no
  dependency needed for a handful of counters).
- Failure-path handling and tests: Postgres down mid-run → transaction aborts, no
  partial state; Redis down → in-process fallback, identical results; LLM
  unreachable → deterministic fallback; truncated input → quarantine.
- `docs/OPERATIONS.md` — Phase 1 monitoring, alerting thresholds, on-call
  ownership per exception class, staged rollout, rollback procedure. Rollback is
  *reactivate a prior ruleset version and rerun*, not *restore a backup*, because
  all state derives from immutable source records. Say that explicitly.

**Exit gate**
- Kill Postgres mid-reconcile → run fails cleanly, database state unchanged, and
  a rerun produces the correct result.
- `REDIS_ENABLED=false` + `AI_PROVIDER=null` → full suite green.
- `reports/run-metrics.json` contains every field the §9 performance measure asks
  for.
- Every log line in a reconcile run carries `run_id`.

---

### M8 — Evaluation harness, then freeze Seed A, then Seed B

*Brief phase: 1 measures + the §9 evaluation protocol.*

**Work**
- `ctl evaluate --truth <dir> --out <dir>` — the **only** code path that reads
  ground truth.
- `scorecard.json` with **all eleven §9 measures**, under separate
  `phase1` / `phase2` top-level keys:
  exact-match rate · composite-match rate · false-match exposure · exception
  coverage · straight-through rate · control-total integrity (Phase 1);
  probable-match precision · probable-match recall · classification quality ·
  time to detect · performance and cost (Phase 2).
- `confusion-matrix.json`, `false-matches.jsonl`, `unresolved.jsonl`,
  `failed-cases.jsonl`.
- Then, in order: **commit the Seed A scorecard** → generate Seed B → change no
  logic, no threshold, no config → run → publish both side by side.

**Exit gate**
- Every §9 measure present and non-null; Phase 2 keys present but null/zero while
  M11–M13 are unbuilt.
- Exception coverage == 100% of unresolved INR value. Anything less is the
  automatic gate failure *"unresolved value can disappear from totals."*
- False-match exposure reported with count **and** INR, and non-trivially earned
  via the M2 decoys.
- The Seed A scorecard commit precedes the Seed B generation commit in
  `git log`. That ordering is the evidence; it cannot be reconstructed later.

**Traps**
- The commit-ordering discipline is the whole point of the fairness rule. If you
  tune after seeing Seed B, say so in `DECISION-LOG.md`. A reported regression
  with a correct diagnosis reads far better than suspiciously identical numbers.

---

## Stage C — Gate surface

### M9 — Frontend

*Brief phase: 1. Satisfies §7 exception visibility, §8 Reproducible totals,
§3 Exception control + Close control.*

**Work** — build in this order, each shippable
1. **Ledger**: the control equation as the hero, per-source and per-partner
   totals, declared vs computed batch totals, the reversal term (D10). Every
   term clickable to rows; every term with a "show query" affordance revealing
   the SQL.
2. **Queue**: virtualized exception table — class, INR, age vs SLA, partner,
   owner, priority, evidence preview.
3. **Exception detail**: evidence panel, lineage to the raw source line, and the
   **match trace** showing each level and why it claimed or declined. Highest-value
   screen in the build.
4. **Close**: decision, full blocking list with values, scorecard, override flow
   with approver selection.
5. **Audit**: chain viewer, `verify chain` status, before/after diffs.
6. **Batches**: ingestion log, quarantine with reason codes and raw line view,
   seal status, `control_total_assertable` shown honestly.
7. **Metrics**: Phase 1 panel and Phase 2 panel, visually separated, never
   combined into a single number.

Plus: `embed.FS`, keyboard-first (`/`, `j`/`k`, `x`, `o`, `a`, `:` palette),
Indian digit grouping (`₹8,43,29,110.00`), IBM Plex Mono tabular numerals for
every numeral, the single-orange discipline (`signal` appears **only** for
unaccounted INR), and D8 masking of `customer_surrogate`.

**Exit gate**
- Every equation term drills to the exact rows; every tile reveals its SQL.
- Phase 1 and Phase 2 metric panels are separate components with separate data
  sources — structurally impossible to average together.
- `go build` on a clean clone serves the UI with no Node toolchain present.
- Role drives affordances: operator sees "Request approval" where approver sees
  "Approve"; a self-approval attempt is refused with the rule named and the
  refusal appears in the audit log.

**Traps**
- No UI action may write a financial source event — that is an automatic gate
  failure. Enforce structurally: the handlers the SPA can reach have no write
  path to `source_record` or `canonical_event.amount`. Prove it with a route
  inventory test, not a code comment.

---

## Stage D — Stretch (brief Phase 2)

### M10 — Design note + architecture diagrams  *(mandatory even with zero Phase 2 code)*

Brief §10 lists the design note as *"Mandatory design note"* under the stretch
submission, and §10 submission format requires a Phase 1 diagram. Neither depends
on any Phase 2 code, so both come first in Stage D — if everything after this
milestone were cut, the stretch submission would still be complete on paper.

**Work**
- `docs/ARCHITECTURE.md` + a committed **Phase 1 architecture diagram** (Mermaid).
- `docs/PHASE2-SCALE.md` at 10M events/day: load shape (~115/s average, ~2,000/s
  peak across four ingestion windows), Kafka partitioned by
  `hash(partner_code, partner_loan_ref)` so per-event ordering survives without
  global ordering, Postgres range partitioning on `business_date`,
  partition-local matching, SLO table, consistency model (close reads only the
  strongly consistent path, never a cache), shadow-mode rollout, ruleset-hash
  rollback, and a **cost number with real instance classes**.
- The audit-chain limitation, named as identified rather than discovered: a
  single global hash chain serialises every write behind one advisory lock and
  caps throughput well below 2,000/s. Fix: per-partition chains with a daily
  Merkle root committed to a global chain.
- `docs/DECISION-LOG.md`: trade-offs, rejected alternatives, what you would build
  next.
- Security, privacy, model-risk and abuse section — brief §10 requires it
  explicitly for the stretch.

**Exit gate.** Every bullet under brief §10 "Phase 2 — Stretch submission" maps
to a named section. Walk the list and tick it.

---

### M11 — Probable matching, level 4

*Brief phase: 2. Satisfies §6 level 4 + the §6 critical rule.*

**Work**
- Feature scorer: scaled `|amount_delta|/amount`, scaled `date_delta_days`,
  `partner_match`, `jaro_winkler(ref_a, ref_b)`, `normalised_ref_equal`,
  `status_compatible`.
- Logistic regression trained **on Seed A ground truth only**. Per-feature
  contribution displayable.
- `score ≥ accept_threshold` → auto-accept, still tagged level 4 everywhere.
- `propose_threshold ≤ score < accept` → `match_proposal`, requires an approver's
  confirmation, **never** enters `match_member` unconfirmed.
- Below propose → unresolved.
- `enabled: false` by default.

**Exit gate**
- Disabled by default; the whole suite passes with it off.
- A below-threshold proposal never reaches `match_member` (property test).
- **Toggling level 4 off leaves every Phase 1 number bit-identical.** This is the
  test that proves advanced matching cannot flatter deterministic results, which
  is what §9's separation rule is actually protecting against.
- Precision and recall reported in the `phase2` scorecard block only.

**Traps**
- Training on anything but Seed A truth contaminates the fairness rule.
- The auto-accept threshold is the entire model-risk surface. Default it off,
  require a ruleset activation with a named actor to change it, and report every
  level-4 match separately so it can never hide inside the deterministic rate.

---

### M12 — AI assist: root-cause narration + exception clustering

*Brief phase: 2. Satisfies §6 probabilistic/AI-assisted logic constraints,
§8 Degraded mode.*

**Work**
- `LLMProvider` interface per D12: `openrouter`, `groq`, `ollama`, `null`.
  `null` is the default.
- Job 1: root-cause narration on an exception from structured, **minimised**
  input — never raw payloads.
- Job 2: clustering similar open exceptions into themes, feeding M13's partner
  trends.
- Typed schema output, validated before display, deterministic fallback string on
  parse failure.
- Surface model name, version, latency, and confidence in the UI.
- The package has **no database write handle at all**. Structural, not a policy
  check.

**Exit gate**
- With no API key set: everything works, AI panels read "AI disabled —
  deterministic mode".
- Malformed model output → fallback string, no crash, and the failure is logged
  and counted in `/metrics`.
- Package-level test: `internal/llm` imports no package with DB write access.
- `AI-DISCLOSURE.md` names the exact provider, model ID, what it generated, what
  you verified, and that it is an optional external dependency.

**Traps**
- A hosted model is an external dependency the brief requires you to disclose.
  Reviewers will not have your key — so the video shows the hosted path and the
  README documents the `ollama` path as the zero-cost reproducible one.
- Never let model output reach a display without schema validation. "Validate
  outputs against a typed schema and deterministic policy gates" is a literal
  requirement.

---

### M13 — Prioritisation model + partner trends

*Brief phase: 2. Satisfies §7 Prioritisation and portfolio insight.*

**Work**
- Transparent, configurable priority over exactly the six factors the brief
  names: value, age, customer impact, close dependency, recurrence, regulatory
  relevance. Weights in config.
- An explanation per exception: *why this one is above that one*, as a
  per-factor contribution breakdown.
- Partner trends: which partner or integration repeatedly creates exceptions,
  over time, by class — answering the §2 partner-management user question.
- A note on how the priority model behaves at scale (§7 asks for this
  explicitly).

**Exit gate**
- Changing one weight in config reorders the queue and the explanation reflects
  it, with no code change.
- Two adjacent rows in the queue can be explained relative to each other.

---

## Stage E — Proof

### M14 — Seed C cold run, honesty pass, demo, submission

**Work**
1. Freeze all logic and config. Tag the commit.
2. Generate **Seed C**, never previously run. Execute the full pipeline.
   Publish three scorecards side by side.
3. Diagnose every regression honestly in `DECISION-LOG.md`, including anything
   that got worse.
4. Clean-environment verification: fresh clone into a fresh container,
   README steps only, no undocumented step.
5. `ASSUMPTIONS.md` complete — every item brief §5 says you must document:
   authoritative source per event type and status; business date, timezone,
   cut-off, grace window, late-arrival policy; amount tolerance and why it is
   safe; rules for reversals, splits, retries, duplicates, finality; the meaning
   of matched/pending/probable/unresolved/resolved/closed; ownership and
   escalation per exception class.
6. `AI-DISCLOSURE.md` complete.
7. Record the demo, ≤ 12:00, ~8 min Phase 1 and ~4 min Phase 2. Upload to Google
   Drive, set link sharing, put the link in the README.

**Exit gate — walk both checklists literally**
- The brief's §13 final checklist, all fifteen items.
- The brief's §8 automatic gate failures, all five, each explicitly disproved:
  no model/UI path can alter or invent a financial source event; no
  low-confidence match is silently reconciled; no unresolved value can disappear;
  rerunning changes nothing without a version change; no real personal data; the
  dataset, result and metrics all reproduce.
- Every one of the six live-modification requests in brief §11 rehearsed:
  change the seed; increase one anomaly rate and explain the metrics; rerun a
  batch and prove idempotency; change a timing window or close threshold through
  config; trace one dashboard total to source records and match decisions;
  explain the most damaging false match and how it was prevented.

**Traps**
- The brief's final checklist has drifting `[Phase 1]` / `[Phase 2]` labels —
  items plainly from the Phase 1 gate section (§8) are tagged `[Phase 2]`, e.g.
  *"Every unresolved INR value appears in the exception queue"* and *"Exact,
  composite, timing, and unresolved outcomes are separated."* Treat **all
  fifteen** as Phase 1 obligations. Do not use a `[Phase 2]` label as permission
  to skip one.
- *"Shortlisted candidates may be asked to modify a rule, seed, or scale
  assumption live."* Everything financial must be config, and you must be able to
  find the file under pressure. Rehearse the six §11 requests on camera-quality
  terminal settings, once.

---

## Appendix A — Brief traceability

### §8 gate-pass controls → milestone

| Control | Where |
|---|---|
| Financial integrity | M5 |
| Source immutability | M3, M4 |
| Idempotency | M3 (transport + business), M5 (run) |
| Determinism | M1, M2, M5 |
| Access control | M6 |
| Segregation of duties | M6 |
| Auditability | M1, M5, M6 |
| Privacy | M2 (synthetic), M9 (masking, D8) |
| Failure isolation | M3, M7 |
| Degraded mode | M7, M12 |
| Reproducible totals | M5, M8, M9 |

### §9 measures → milestone

| Measure | Phase | Where |
|---|---|---|
| Exact-match rate | 1 | M8 |
| Composite-match rate | 1 | M8 |
| False-match exposure | 1 | M8 (earned via M2 decoys) |
| Exception coverage | 1 | M8 |
| Straight-through rate | 1 | M8 |
| Control-total integrity | 1 | M5, M8 |
| Probable-match precision | 2 | M11 |
| Probable-match recall | 2 | M11 |
| Classification quality | 2 | M8 confusion matrix |
| Time to detect | 2 | M6 (`first_seen_ts`), M8 |
| Performance and cost | 2 | M7 (`run_metrics`), M8 |

### §4 anomaly classes → generator injector

| Class | Brief phase | Injector |
|---|---|---|
| Missing event | 1 | `anomaly/missing.go` |
| Duplicate event | 1 | `anomaly/duplicate.go` |
| Amount mismatch | 1 | `anomaly/amount.go` |
| Status mismatch | 1 | `anomaly/status.go` |
| Timing difference | 1 | `anomaly/timing.go` |
| Composite match | 1 | `anomaly/composite.go` + `anomaly/decoy.go` |
| Reference mismatch | 2 | `anomaly/reference.go` |
| Orphan reversal | 2 | `anomaly/orphan_reversal.go` |
| Schema drift or breach | 2 | `anomaly/schema_drift.go` |
| Control-total mismatch | 2 | `anomaly/control_total.go` |

### Deliverables (§10) → milestone

| Deliverable | Where |
|---|---|
| Source code, meaningful commit history | all |
| README: setup, architecture, commands, assumptions, limitations | M14 |
| One-command generation / startup / test / evaluation | M0 (`ctl demo`) |
| Config for seeds, anomaly rates, cut-offs, tolerances, ownership | M1, M2, M6 |
| Tests: generation, validation, matching, idempotency, close, failure paths | M2–M7 |
| Mandatory Phase 2 design note | M10 |
| Advanced matching + safeguards + evaluation + deterministic fallback | M11, M12 |
| Decision log | M10, M14 |
| Separated Phase 2 metrics and failure cases | M8, M11 |
| Security, privacy, model-risk, abuse for the stretch | M10 |
| Production path: monitoring, ownership, rollout, reconciliation, rollback | M7, M10 |
| Phase 1 diagram + Phase 2 scale design | M10 |
| Demo ≤ 12 min | M14 |

---

## Appendix B — Open questions

Not blocking; each has a stated default that will be used if unanswered.

1. **Exact LLM provider and model ID.** Default: OpenRouter with a free-tier
   model for the demo, `ollama` + `llama3.2:3b` (already pulled locally) as the
   documented zero-cost path. `qwen2.5:3b-instruct` is not pulled; say the word
   and it will be.
2. **Business dates.** Default: `2026-09-14/15/16` with an 18:00 IST cut-off.
   Needs a one-line change if submission moves.
3. **GitHub repo name and owner.** Default: `colending-control-tower` under the
   account owning `theofficialayush.kumar@gmail.com`.
4. **Redis.** Kept in `docker-compose.yml` with `REDIS_ENABLED` defaulting to
   `false`, so the deterministic path is what tests and reviewers exercise, and
   the streaming path is a demonstrated option rather than a dependency.
5. **Seed C timing.** Default: generated at M14 only, after the logic freeze
   commit, so its first run is genuinely cold.
6. **The brief's confidential PDF is gitignored.** If you intended to commit it,
   say so — but on a public repo it should stay out.
