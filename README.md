# Co-lending Control Tower

An operational control for co-lending reconciliation: every rupee traceable,
every break owned, every close decision supported by evidence.

> **The invariant.** No financial outcome may depend on message arrival order or
> wall-clock time. Ordering comes from stored fields and an explicit `ORDER BY`.
> Time comes from the simulated clock.

**Status: Phase 1 gate complete, Phase 2 stretch in progress.** The audit
chain, the operator directory, authentication, the deterministic generator,
ingestion, the canonical model, deterministic reconciliation (matching, the
state machine, the control equation), the owned and prioritised exception
queue, close-or-hold with segregation of duties, observability and run
metrics, the evaluation harness (scorecard against generator ground truth,
Seed A and Seed B), and the full operator UI (ledger, batches, exception
queue, close, audit, metrics) are working — that is the brief's mandatory
gate, M0 through M9. The Phase 2 stretch — architecture and scale design
(M10), level 4 probable matching (M11), AI-assisted root-cause narration
and exception clustering behind a swappable, read-only model provider
(M12), and the six-factor prioritisation model with partner trends (M13) —
is also in. M14 is done: logic was frozen (`git tag v1.0.0-freeze`), Seed C
was generated cold and run once, and the three scorecards are side by side
in [docs/SCORECARDS.md](docs/SCORECARDS.md) with every regression the cold
run found written up in [docs/DECISION-LOG.md](docs/DECISION-LOG.md). The
brief's checklists are walked item by item in
[docs/SUBMISSION.md](docs/SUBMISSION.md). See
[docs/BUILD-PHASES.md](docs/BUILD-PHASES.md) for the milestone plan,
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how Phase 1 fits together,
and [docs/PHASE2-SCALE.md](docs/PHASE2-SCALE.md) for the 10M-events/day
design.

---

## Run it

**Prerequisites:** Go 1.25+, Docker.

```bash
cp .env.example .env          # optional; the defaults work
docker compose up -d          # Postgres 16 and Redis 7

go run ./cmd/ctl demo --seed a               # generate, ingest, reconcile, close, evaluate — one command, ~40 s
go run ./cmd/ctl serve                       # http://localhost:8080
```

`ctl demo` runs the whole documented flow for one seed into an empty
database: migrate, seed the directory, set the simulated clock, activate the
ruleset, generate the feeds and ground truth, ingest, canonicalize,
reconcile, verify the audit chain, sync the exception queue, decide
close-or-hold for every business date, and evaluate against ground truth.
Each step is the same command you could type by hand (listed below), and
the result lands in `reports/eval-seed-a/`. To run a second seed into the
same local database, add `--reset`, which truncates every table including
the audit chain — it refuses to do that to anything not on localhost.

```bash
go run ./cmd/ctl demo --seed b --reset       # the fresh evaluation seed
go run ./cmd/ctl demo --seed c --reset       # the held-out cold-run seed
```

If you would rather run the steps yourself:

```bash
go run ./cmd/ctl migrate                     # apply the schema
go run ./cmd/ctl users seed --actor <you>    # seed the directory from config/users.yaml
```

If ports 5432 or 6379 are already bound, set `POSTGRES_PORT` / `REDIS_PORT` in
`.env` and update `DATABASE_URL` to match.

Sign in with any seeded account — they are listed on the sign-in screen, and in
`config/users.yaml`:

| User | Role | Password |
|---|---|---|
| `priya.ops` | operator | `operator-demo-2026` |
| `anita.fin` | approver | `approver-demo-2026` |
| `sameer.audit` | auditor | `auditor-demo-2026` |

These are synthetic assessment fixtures, published deliberately so the product
can be run from a clean clone. Nothing here is or resembles a real credential.

### Commands

```
go run ./cmd/ctl version                 build identity
go run ./cmd/ctl doctor                  check that configured dependencies are reachable
go run ./cmd/ctl migrate                 apply forward-only schema migrations
go run ./cmd/ctl users seed --actor …    seed the operator directory
go run ./cmd/ctl ingest --dir …          validate and ingest source feeds
go run ./cmd/ctl canonicalize --actor …  normalise accepted records to the canonical model
go run ./cmd/ctl trace --id …            retrieve the source line behind a canonical event
go run ./cmd/ctl reconcile [--business-date <date>] --actor <user>
                                          run deterministic matching and the control equation
go run ./cmd/ctl verify chain            verify the audit hash chain
go run ./cmd/ctl verify full --actor …   recompute from zero, compare to live state
go run ./cmd/ctl exceptions sync --actor …
                                          open owned exceptions for unresolved events and control-total breaks
go run ./cmd/ctl exceptions list [--status …] [--classification …] [--explain]
                                          list the exception queue in priority order, optionally with every factor
go run ./cmd/ctl exceptions explain --a … --b …
                                          why one exception ranks above another, factor by factor
go run ./cmd/ctl exceptions override --id … --actor … [--approver …] --reason …
                                          override an exception, enforcing segregation of duties
go run ./cmd/ctl exceptions comment --id … --actor … --body …
                                          add a comment/evidence reference to an exception
go run ./cmd/ctl close --business-date … --actor …
                                          produce a reproducible close-or-hold decision
go run ./cmd/ctl evaluate --truth … --out … [--seed …]
                                          score the live database against generator ground truth
go run ./cmd/ctl proposals list|confirm --id … --actor …
                                          list and confirm M11 level-4 probable-match proposals
go run ./cmd/ctl trends                  partner trends: who repeatedly creates exceptions, by class, over time
go run ./cmd/ctl demo --seed a|b|c [--reset]
                                          the full documented flow for one seed, end to end
go run ./cmd/ctl db reset --i-understand-this-destroys-the-audit-chain
                                          sandbox only: truncate every table (localhost only)
go run ./cmd/ctl serve --addr :8080      serve the API and embedded UI
```

The HTTP API adds `GET /api/ai/status`, `GET /api/exceptions/{id}/narrative`
and `GET /api/exceptions/clusters` for M12, and `GET /api/exceptions/ranked`,
`GET /api/exceptions/compare?a=&b=` and `GET /api/trends/partners` for M13.
All are reads.

`go run ./cmd/ctl` with no arguments lists every command.

### Prioritisation

The exception queue is ordered by a transparent weighted sum over the six
factors brief §7 names — value, age, customer impact, close dependency,
recurrence, regulatory relevance — with the weights, scaling caps and
per-classification tables in [`config/priority.yaml`](config/priority.yaml).
The file is hashed and the hash is returned beside every ranked list. Every
row carries its per-factor breakdown, and any two rows can be explained
relative to each other:

```bash
go run ./cmd/ctl exceptions list --explain
go run ./cmd/ctl exceptions explain --a <id> --b <id>
go run ./cmd/ctl trends
```

Change one weight in the file and the queue reorders on the next read — no
restart, no code change. [docs/PRIORITY.md](docs/PRIORITY.md) has the
scaling rules, the explanation format, and how the model behaves at scale.

### AI assistance (optional)

Off by default. Every AI surface then reads "AI disabled — deterministic
mode" and the product is complete without it. To turn it on, set
`AI_PROVIDER` in `.env`:

```bash
AI_PROVIDER=ollama AI_TIMEOUT=120s go run ./cmd/ctl serve     # local, free, no key; needs `ollama pull llama3.2`
AI_PROVIDER=groq AI_API_KEY=… go run ./cmd/ctl serve           # hosted
AI_PROVIDER=openrouter AI_API_KEY=… go run ./cmd/ctl serve     # hosted
```

What a model may see, what it may say, and what was actually used are in
[AI-DISCLOSURE.md](AI-DISCLOSURE.md). The short version: two jobs (narrate
one exception's root cause; cluster the open queue into themes), from
minimised structured input, validated against a typed schema and policy
gates, with a deterministic fallback on any failure and a counter in
`/metrics` for each failure class. The AI packages cannot write to the
database — structurally, and there is a test that proves it.

### Tests

```bash
go test ./...
```

The suite runs with no external dependency: no database, no Redis, no model
backend. That is deliberate — the deterministic path is the one that must always
be exercisable.

Every package's pure logic — the generator, ingestion parsing, canonical
normalisation, matching — is covered this way, with no database reachable at
all.

**With Postgres running**, each package's `*_db_test.go` files additionally
exercise persistence, idempotency and the database's own constraints — several
packages truncate and reuse the same shared tables, so run them one package at
a time rather than letting `go test` fan packages out concurrently:

```bash
go test -p 1 -timeout 30m ./...
```

`-timeout 30m` matters: `internal/match`'s DB suite alone takes ~9 minutes
on the reference machine and longer through a container's network hop, and
Go's default per-package limit is 10.

Without `-p 1`, two packages' DB suites can run against the same live
database simultaneously and contend over the same rows — a real limitation of
testing against one shared instance rather than a fault in either package.

### Frontend

The built UI is committed under `web/dist` and embedded into the binary, so a
clean clone can `go build` and serve the whole product with no Node toolchain
present. To change it:

```bash
cd web && npm ci && npm run build      # rebuild dist/, then rebuild the Go binary
cd web && npm run dev                  # or develop against a running `ctl serve`
```

---

## What is built today

### Audit chain

Append-only and tamper-evident. Each row commits to its predecessor:

```
hash = sha256(prev_hash || canonical_json(content))
```

Every state change writes an audit row **in the same transaction as the change
itself** — no transition, no state change. That is what will later let control
totals be recomputed as a fold over the log, independently of the tables holding
current state, so a disagreement between the two localises a missing transition
to a range of sequence numbers.

Writers serialise on a transaction-scoped advisory lock over the chain, because
reading the tip and appending after it must be atomic or two writers fork the
chain.

```bash
go run ./cmd/ctl verify chain
# chain "global" intact: 15 rows verified
```

Tamper with any historical field and verification reports the first break by
sequence number and exits non-zero.

Two constraints are worth knowing:

- **Payloads may not contain floating-point numbers.** JSON round-trips
  reformat them unpredictably, which would make a correct chain fail
  verification. Amounts go in as exact decimal strings, which is the right
  representation for money anyway. The rule is enforced, not documented-and-hoped.
- **Timestamps are truncated to microseconds** before hashing, matching what
  Postgres `timestamptz` actually stores. Hashing nanosecond precision the
  column cannot hold makes every row fail verification on read-back.

A single global chain serialises every write behind one lock and will not
survive Phase 2 scale. The replacement — per-partition chains with a daily
Merkle root — is in the design note.

### Authentication and roles

| Role | Capabilities |
|---|---|
| `operator` | read, act, request approval |
| `approver` | everything an operator can do, plus authorising overrides and deciding close — **never their own** |
| `auditor` | read only |

- **argon2id** password hashing (64 MiB, t=3, p=2), PHC-encoded, parameters read
  from the hash so a future cost increase does not invalidate stored hashes.
- **Unknown users and wrong passwords are indistinguishable**, by response and by
  timing: a failed lookup still burns an equivalent verification, so latency
  cannot enumerate the directory.
- **Sessions are HS256 JWTs in an HttpOnly, SameSite=Strict cookie.** The signing
  algorithm is pinned; a token declaring `alg: none` is rejected, and there is a
  test for it. Page script cannot read the token.
- **CSRF** is defended by the SameSite cookie plus a required
  `Content-Type: application/json` on every state-changing request — a
  cross-site form cannot set that header.
- **Login throttling** after 5 failures per user+IP, which also bounds how fast a
  caller can grow the audit log with refused attempts.
- **There is no default signing secret.** Unset, `ctl serve` generates a random
  one and warns. A baked-in default would give every deployment that forgot to
  override it a forgeable session.
- **Refused attempts are recorded.** A failed login writes an audit row. So will
  a refused self-approval, once the override flow exists — a denied action that
  still leaves evidence is the point.

Segregation of duties is enforced by `authz.CheckSegregationOfDuties`, kept as a
free function so every call site is greppable: the control is only as good as
the guarantee that no approval path bypasses it.

`ctl users seed` is idempotent. A user already matching the spec is left
untouched and writes no audit row — re-running a seed must not manufacture a
trail of changes that did not happen.

### Directory

Seeded from `config/users.yaml`. No external identity provider: the
clean-environment run must not depend on a third party. `AuthProvider` is the
seam where a real IdP would attach.

The seed **refuses a file with fewer than two enabled approvers**. With one,
every approval would necessarily be a self-approval, and segregation of duties
would appear to pass only because nothing could ever be approved.

### Ingestion

Source feeds land as immutable records. Nothing is ever discarded: a row that
breaches its contract is still written, with `ingest_status = 'quarantined'`
and a reason code, because "we dropped it" is not an acceptable answer to
"where did this rupee go".

```bash
go run ./cmd/gen  --config config/generator.seed-a.yaml --out data/seed-a --truth truth/seed-a
go run ./cmd/ctl ingest --dir data/seed-a --dry-run      # decides everything, writes nothing
go run ./cmd/ctl ingest --dir data/seed-a --actor priya.ops
```

Everything that decides an outcome — which rows are accepted, what each batch
totals, which business event arrived twice — is a pure function of the file
bytes, the partner contract and the ruleset window. `--dry-run` touches no
database, no Redis and no clock, which is also why that whole layer is tested
without them.

**Three kinds of idempotency, three distinct keys**, and they behave
differently on purpose:

| Level | Key | Behaviour |
|---|---|---|
| Transport | `sha256` of the raw file bytes | Skipped: zero new records, one audit row. **Not** an exception — a redelivered file is a retry. |
| Batch | `(partner, source, batch_id)` | Sealed once. Reconciliation refuses to run on an unsealed batch. |
| Business event | `business_event_id` | **An exception.** Something upstream submitted twice, and only a person should decide whether that was a duplicate delivery or a duplicate disbursement. |

Full detail, including the per-source field contracts and the format traps each
partner's representation sets, is in [docs/CONTRACTS.md](docs/CONTRACTS.md).
The short version:

- **No `float64` anywhere in the amount path.** P003 sends amounts as a
  float-looking token; parsed through `float64` it becomes
  `125000.00000000001` and control totals drift by paise. `internal/money`
  parses the token as a decimal string into integer paise, and its tests
  demonstrate the drift that would otherwise happen.
- **The cut-off boundary is tested at 17:59, 18:00 and 18:01 for all three
  timestamp representations.** Epoch millis read in UTC, or naive-local
  timestamps parsed as UTC, both file records on the wrong business date.
- **A truncated file is rejected whole**, and no batch it would have
  contributed to is sealed. A partial final row is indistinguishable from a
  complete short one.

The transport is an in-process queue by default and a Redis Stream with a
single draining consumer when `REDIS_ENABLED=true`. It carries work items, not
decisions: every read that decides an outcome has its own `ORDER BY`, so
swapping transports cannot change a rupee.

### Canonical model

Every accepted source record normalises to exactly one canonical event — the
only shape matching, the control equation and the exception queue ever read.
A partner-specific quirk never leaks past this boundary.

```bash
go run ./cmd/ctl canonicalize --actor priya.ops
go run ./cmd/ctl trace --id <canonical_id>       # retrieve the untouched source line behind it
```

- **Status never defaults to success.** Three source vocabularies map onto
  `SUCCESS | PENDING | FAILED | REVERSED` through a table in the active
  ruleset; `source_status` is kept verbatim beside it. A status the ruleset
  does not recognise becomes a fifth value, `UNKNOWN`, and raises a finding —
  it never falls through to `SUCCESS`. Assuming an unrecognised status means
  the money moved is the single most expensive default available here.
- **The customer surrogate is derived, never received** (delta D7 — no
  source contract requires a customer identifier at all). Its inputs are a
  ruleset value, not a code constant, so the assumption is versioned and a
  reviewer who disagrees with it can supply a different key. A record missing
  any component of the key gets no surrogate at all, never one derived from a
  partial key — see [docs/ASSUMPTIONS.md](docs/ASSUMPTIONS.md).
- **Lineage is a round trip, not a claim.** `canonical_id` is derived from
  `(partner, source, raw_location, payload_hash)`, never allocated, so
  re-canonicalising the same record twice produces the same id — which is
  what lets `ctl trace` retrieve the exact untouched source line behind any
  canonical row, and what M5's `verify full` will rely on to rebuild state
  from zero and compare hashes.
- **Canonicalisation is idempotent and its own step.** Re-running it over an
  unchanged set of source records writes nothing new — no new canonical
  events, no new audit rows. Re-normalising under a *different*, corrected
  ruleset is deliberately not a side effect of running it twice; that is a
  new decision about existing records and will get its own audited path.

### Reconciliation — matching, the state machine, the control equation

Deterministic matching across four levels (brief §6 levels 1, 2, 3 and 5 —
level 4, probable matching, is Phase 2 stretch work), a single authoritative
state per canonical event, and a control equation that must balance in count
and INR on every run, per batch, with `unaccounted == 0` exactly.

```bash
go run ./cmd/ctl reconcile --actor priya.ops               # process every unresolved/pending event
go run ./cmd/ctl reconcile --business-date 2026-09-14 --actor priya.ops
go run ./cmd/ctl verify full --actor priya.ops              # ledger fold: recompute from zero, compare
```

**The levels.**

- **L1 exact** — one originator, one LMS booking (where present), one bank
  leg for the same business event, agreeing exactly on amount, currency,
  canonical status, and business date within the configured window.
- **L2 composite** — arithmetic sum is necessary but never sufficient.
  A *referenced* split, where every leg carries the instruction reference
  back, needs no search: the reference is corroboration enough on its own.
  An *unreferenced* split or a many-to-one net settlement is found by a
  bounded subset-sum search within `(partner, business_date)`, and is
  accepted only when the fan-out found also falls inside the configured
  corroboration bound. A sum that is exact but exceeds that bound is never
  silently accepted — it surfaces unresolved with a `POSSIBLE_COMPOSITE`
  hint, evidence attached.
- **L3 timing** — absent from a source but still inside the ruleset's
  cut-off-plus-grace window against the *simulated* clock: `pending`, with a
  stored `expires_at`. Not an exception yet. Applies uniformly to every
  source, including an orphan reversal with no originating instruction
  anywhere — it gets the same grace before becoming unresolved.
- **L5 unresolved** — the fallback, and never a silent one: every subject
  that reaches it carries a `match_trace` row per level actually evaluated,
  naming exactly why each one declined. That trace is queryable without
  re-running anything, which is the difference between an exception queue
  and a black box.

**Why the decoy sum-match is never matched.** A decoy's value is
constructed to equal the sum of several *unrelated* instructions — each of
which already has its own separate, correct settlement. By the time the
composite search runs, those instructions are already `matched` at L1 and
are therefore never candidates at all; the decoy's search finds no available
combination and is declined, not because its arithmetic was rejected but
because nothing eligible was ever offered to it. On seed A, 18 decoys ship
and all 18 land unresolved.

**Three enforcement layers**, not one:

1. **Structural.** `canonical_event.recon_state` is the single authoritative
   column (delta D5), and `match_member`'s `UNIQUE(canonical_id)` makes
   `one_accepted_match_per_event` a database constraint — a second acceptance
   for an already-matched event is refused outright, not merely avoided by
   convention.
2. **Assertion.** After every run, `accepted = matched + pending + unresolved`
   is asserted per `(source_system, batch_id)`, in both count and INR, with a
   loud failure naming the offending batch and the exact delta. Reversals
   surface as their own term (delta D10) rather than folding invisibly into
   `matched`.
3. **Ledger fold.** `ctl verify full` re-derives canonical events and
   matching from `source_record` alone — via the identical pure functions the
   live system runs, not a second implementation — and compares the result
   to the live tables, reporting the first `canonical_id` where they diverge.
   "Recompute from zero" here means a fresh in-memory call to the same
   deterministic code, not a separate Postgres schema: the property being
   proved is that the functions agree with themselves, and that only
   requires calling them again.

**Determinism.** Every candidate set the matcher builds is sorted before
being searched — by business date, then source system, then source record id,
and nothing else. No map iteration, no goroutine, no insertion order is ever
allowed to change an outcome; `TestRunIsDeterministic` feeds the matcher the
same events in two different input orders and asserts byte-identical output.

**Reruns are true no-ops.** `match_group_id` is derived from the level and
its sorted members, never allocated, so re-matching an already-matched event
writes nothing new. A rerun of a fully reconciled batch produces zero new
groups, zero new transitions, and zero new audit rows — verified directly.

---

## Design notes

**Configuration is split deliberately.** The environment (`.env`) selects
infrastructure — which database, which transport, which model provider — and can
never change a rupee. Financial rules live in hashed, versioned, actor-activated
rulesets. If a value can change a rupee, it does not belong in the environment.

**One artefact to run.** The UI is embedded in the Go binary. There is no
Makefile: `make` is not universally present, and requiring it would add an
undocumented prerequisite to the clean-environment check. `go run ./cmd/ctl` is
the entry point.

**The palette reserves one colour.** `--signal` orange appears in exactly one
circumstance across the entire product: money the system cannot account for.
When the control equation balances, there is no orange anywhere on screen.

---

## Demo

The 12-minute script and the six live-modification rehearsals are in
[docs/SUBMISSION.md](docs/SUBMISSION.md). **Video link:** _not yet
recorded — the Google Drive link goes here._

## Results

| | Seed A (tuned) | Seed B (fresh) | Seed C (cold) |
|---|---|---|---|
| Exact / composite match | 77.9 % / 6.06 % | 78.0 % / 6.10 % | 78.7 % / 6.13 % |
| **False matches** | **0** | **0** | **0** |
| Exception coverage | 100 % | 100 % | 100 % |
| Straight-through | 83.9 % | 84.1 % | 84.8 % |
| Control totals | 27/27 · ₹0 unaccounted | 27/27 · ₹0 | 27/27 · ₹0 |

Full tables, the confusion matrix, the Phase 2 block, and what the cold run
found: [docs/SCORECARDS.md](docs/SCORECARDS.md).

## Known limitations

- **The Seed C cold run found five things**, all written up in
  [docs/SCORECARDS.md](docs/SCORECARDS.md) and the decision log's honesty
  pass, four of them fixed in two labelled post-freeze commits: level 4 was
  inert (a hard-coded bound); declared control-total breaks never became
  exceptions; level 4 auto-reconciled amount mismatches until a policy gate
  stopped it; and the evaluator let level 4 flatter two Phase 1 figures.
  The fifth — exceptions stay open after their event is matched later — is
  measured (`phase2.level4.open_exceptions_on_matched_events`) and is the
  first item on the next-work list.
- There is no UI for level-4 proposals; `ctl proposals list|confirm` is the
  only surface.
- `ctl reconcile --business-date D` scopes the *report* to D; the candidate
  set it matches against is always every unresolved-or-pending canonical
  event, not just D's. Filtering the input by date would silently exclude a
  legitimate composite counterpart dated a day either side, which is exactly
  what `matching.window_days` exists to allow.
- `ctl verify full`'s "recompute from zero" is a fresh in-memory call to the
  same pure functions, not a separate Postgres schema — see the
  reconciliation section above for why that is the honest scope of the
  property being proved.
- **P003 declares no control totals.** Nine of seed A's twenty-seven batches
  therefore cannot be balanced against anything. They are recorded as
  `control_total_assertable = false` with a null verdict, and a database
  constraint makes it impossible to record them as balanced. This is a real
  gap in what can be asserted about that feed, not a check that passes.
- The login throttle is in-process, which is the right scope for one binary and
  the wrong scope for several.
- Session role is carried in the token, so a role change takes effect at expiry
  rather than immediately. A session table would reverse that trade if
  revocation mattered more.
