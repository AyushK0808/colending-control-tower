# Operations

Phase 1 monitoring, alerting, ownership, rollout and rollback for the
Co-lending Control Tower. This is the "production path" the brief's §13 and
deliverables table ask for — written against what M0–M7 actually built, not
an aspirational future system.

---

## 1. Phase 1 monitoring

### Surfaces

| Endpoint | What it answers | Auth |
|---|---|---|
| `GET /healthz` | Is the process up at all? | none |
| `GET /readyz` | Can the process actually serve — is the database reachable? | none |
| `GET /metrics` | Prometheus text exposition: request counters, DB reachability, open-exception gauges | none |
| `reports/run-metrics.json` | Wall time per stage, rows/sec, memory high-water, dataset size, environment, per `ctl` command invocation | file, not a service |
| `run_metrics` table | The same data as the JSON report, queryable and joinable against `audit_log` by `run_id` | via `psql` / a BI tool |
| `ctl verify chain` | Is the audit hash chain intact? | operator credential (local) |

`/healthz`, `/readyz` and `/metrics` are deliberately unauthenticated. A probe
or scrape target that needs a session cookie is one that pages you at 3am for
the wrong reason, or worse, silently stops being scraped when its credential
expires.

### What `/metrics` exposes today

```
colending_http_requests_total            counter
colending_http_request_errors_total      counter   (5xx responses)
colending_db_up                          gauge     (1 reachable, 0 not)
colending_audit_log_rows_total           counter
colending_exceptions_open{status=...}    gauge
colending_exceptions_open_inr_total{status=...}  gauge
```

This is a hand-rolled exposition — no metrics client library — because the
brief asks for "a handful of counters," and a dependency is not proportionate
to that. It is a starting point, not a finished SRE surface: Phase 2 would add
histogram-shaped latency buckets and per-route breakdowns once there is a real
on-call rotation to tune alert thresholds against.

### Structured logs

Every `ctl` command that changes state (`ingest`, `canonicalize`, `reconcile`,
`exceptions sync`, `close`) emits `log/slog` JSON lines carrying `run_id` and
`rule_version` on every line of that run, plus `business_date` where the
command is scoped to one and `batch_id` on the per-batch lines `ingest`
emits. `LOG_FORMAT=json` (the default) is what a log aggregator should be
pointed at; `LOG_FORMAT=text` is for a terminal demo. The HTTP server logs one
line per API request with method, path and status.

Because `run_id` is derived deterministically from the simulated clock and
the active rule version (see `match.RunID`, `canonical.RunID`,
`ingest.RunID`, `exception.SyncRunID`) rather than allocated, it is computed
*before* the run starts — so the very first log line of a run already carries
the same `run_id` its last line will, and every line in between can be
filtered to exactly one run with one `grep` or one log-aggregator query.

### Alerting thresholds (Phase 1 recommendation)

| Signal | Threshold | Action |
|---|---|---|
| `colending_db_up == 0` | any duration | Page immediately — the control tower cannot serve or record decisions |
| `/readyz` returns 503 for > 2 minutes | sustained | Page — same as above, from outside the process |
| `colending_http_request_errors_total` rate | > 1% of requests over 5 min | Warn; investigate before it becomes a page |
| `ctl verify chain` (run in CI / a scheduled job) | any non-zero exit | Page — the audit chain itself is what every other control's evidence rests on |
| `colending_exceptions_open{classification="control_total_mismatch"}` | > 0 for > 15 minutes on a business date that should have closed | Page Finance (see ownership below) — close is blocked and stays blocked until this clears |
| `colending_exceptions_open_inr_total` (any status) | exceeds a configured materiality threshold | Warn Risk and compliance |
| `run_metrics.wall_ms` for `reconcile` | > 2x the trailing 7-run median | Warn — investigate before the dataset grows into a real SLO breach |

These are starting points, not tuned SLOs: Phase 1 has no production traffic
history to calibrate against. The Phase 2 design note is where a real
on-call rotation, paging integration and tuned thresholds belong.

---

## 2. On-call ownership per exception class

Reproduced from `config/ownership.yaml`, which is itself brief §7's
ownership table verbatim. This file is the single source of truth — this
table exists so an on-call engineer does not have to open a YAML file at 3am,
not to compete with it.

| Exception class | Default owner | Escalation |
|---|---|---|
| Missing or malformed partner event | Partner operations / integration support | Partner operations lead → Partner management |
| Duplicate business event | Engineering / source partner | Integration engineering → Source partner technical contact |
| Amount or allocation mismatch | Finance / lending operations | Finance reconciliation lead → Lending operations |
| Status mismatch | Operations, with engineering investigation where required | Co-lending operations → Engineering |
| Orphan reversal | Finance and engineering | Finance reconciliation lead → Integration engineering |
| Schema or contract breach | Integration engineering | Integration engineering → Partner management |
| **Control-total mismatch** | **Finance** | Finance reconciliation lead → Head of Finance Operations |
| Unresolved / unclassified | Co-lending operations | Co-lending operations → Product and engineering |

**Control-total mismatch is the one class that is never overridable** —
`internal/exception.Override` refuses it unconditionally, at every exposure
and for every approver, and the refusal itself is audited
(`exception.override.refused_not_overridable`). Close stays blocked (`ctl
close` / `POST /api/close` returns `hold`) until Finance resolves the
underlying batch break. On-call for this class is a page, not a ticket.

---

## 3. Staged rollout

Nothing in this system has a network dependency at request time other than
Postgres (and, optionally, Redis for the ingestion transport), so rollout is
a matter of the schema and the active ruleset, not a fleet of services.

1. **Migrate first, deploy second.** `ctl migrate` is forward-only and
   idempotent — running it twice applies nothing the second time — and every
   migration is a single transaction, so a partially-applied migration is
   never recorded as complete (`store.applyOne`). Run it against the target
   database before the new binary is live.
2. **Canary the ruleset, not the binary.** A rule change is activated with
   `ctl ruleset activate --file <yaml> --actor <you>`, which is itself
   audited and hashed. Activate on a staging database first, run `ctl
   reconcile` and `ctl verify full` against it, and only then activate the
   same file (same hash) against production.
3. **Roll the binary behind the existing schema.** Because environment
   configuration (`internal/config`) never decides a financial outcome —
   only rulesets do — a new binary can be deployed against an unchanged
   schema and ruleset with no coordinated cutover: it will produce the exact
   same reconciliation result as the binary it replaces, which `ctl verify
   full` can confirm directly.
4. **Verify before declaring the rollout complete.** `ctl verify chain` and
   `ctl verify full --actor <you>` are the two commands that turn "it looks
   fine" into a comparison against independently recomputed state.

---

## 4. Rollback

**Rollback in this system is "reactivate a prior ruleset version and rerun,"
never "restore a backup."**

This is not a stylistic preference. Every financial outcome in this system is
*derived*: canonical events are a pure function of source records and a rule
version (`canonical.Normalise`), match decisions are a pure function of
canonical events and a rule version (`match.Run`), and the exception queue
and close decision are in turn derived from those. Source records themselves
are append-only and immutable (`source_record_is_immutable` trigger,
M3). Nothing downstream of ingestion is a hand-editable system of record — it
is a recomputation over state that never changes retroactively.

Restoring a database backup would throw away every audit row, every
canonical event, and every match decision made since the backup was taken —
including ones that were correct. It would also silently violate the brief's
automatic gate failure "rerunning a batch duplicates results or changes
financial outcomes without a configuration/version change," because a
restored backup *is* an out-of-band change to financial outcomes with no
audited configuration change behind it.

The correct rollback, when a rule change produces a wrong result:

1. `ctl ruleset activate --file config/ruleset.<prior-version>.yaml --actor <you>`
   — this is audited (`ruleset.activated`, with the before/after hash) and,
   if the prior file's hash is already the active one, is a provable no-op
   rather than a silent skip.
2. `ctl reconcile --actor <you>` (and `ctl exceptions sync`, `ctl close` as
   needed) — rerun under the reactivated rules. Because `canonical_id` and
   `match_group_id` are derived, not allocated, from the (partner, source,
   line, payload hash) and (level, member set) they represent respectively,
   re-deriving them under the old rules reproduces exactly the old result —
   nothing is duplicated, and nothing new is invented.
3. `ctl verify full --actor <you>` — confirms the live state now agrees with
   a from-scratch recompute under the reactivated ruleset.

Source data is never touched by any of this. That is what makes it safe to
run repeatedly, and auditable end to end: the audit chain shows the
mistaken ruleset's activation, every decision made under it, the rollback
activation, and every decision made after — a complete, tamper-evident
history of the incident, not a gap where a backup was silently swapped in.

---

## 5. Degraded mode

Verified operational, not merely claimed:

- **Redis down / disabled** (`REDIS_ENABLED=false`, the default): ingestion
  runs over `queue.InProcess` — same code path, same results, no external
  dependency. The full test suite runs this way by default.
- **AI unreachable / disabled** (`AI_PROVIDER=null`, the default): no
  Phase 2 AI-assist package exists yet (M12 is unbuilt), so there is nothing
  to fall back *from* — core ingestion, deterministic reconciliation, the
  exception queue, close, and reporting are the only code paths that exist,
  and none of them import an AI client. `internal/config.Env.AIEnabled()` is
  the one place a future integration would check before attempting a call.
- **Database down**: `/readyz` reports `503` immediately rather than a
  process that looks alive but cannot serve; `/healthz` still reports `200`
  because the process itself has not crashed. `/metrics` still answers, with
  `colending_db_up 0` and the database-backed gauges omitted rather than
  guessed at.
- **Malformed or truncated input**: quarantined per row (or, for a truncated
  file, whole) with the untouched bytes preserved — never silently dropped,
  never poisoning the rest of the batch (`internal/ingest`, M3;
  regression-tested in `ingest_test.go` / `ingest_db_test.go`).

See `internal/store/store_db_test.go` for the automated proof that a
connection lost mid-transaction leaves zero partial state and that a
subsequent, ordinary run succeeds cleanly afterward.
