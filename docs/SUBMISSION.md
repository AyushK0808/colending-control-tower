# Submission — checklists walked literally

M14's exit gate is to walk the brief's two checklists item by item and,
for each, point at the thing that satisfies it or say plainly that it is
not satisfied. Both lists are quoted from the brief verbatim.

## Brief §13 — final checklist, all fifteen

The brief's `[Phase 1]` / `[Phase 2]` tags are reproduced as printed, but
every item is treated as a Phase 1 obligation (see
[BUILD-PHASES.md](BUILD-PHASES.md), M14 traps).

| # | Item | Status | Evidence |
|---|---|---|---|
| 1 | [Phase 1] The core runs from a clean environment within the stated time-box. | ✅ | `docker compose up -d && go run ./cmd/ctl demo --seed a` — ~40 s on the reference machine, Go and Docker the only prerequisites; the UI is embedded so no Node toolchain is needed. Verified on a fresh clone in a container: see *Clean-environment run* below. |
| 2 | [Phase 1] A documented seed regenerates the same feeds and ground truth. | ✅ | `config/generator.seed-{a,b,c}.yaml`; `truth/seed-*` are committed and regenerate byte-identical (`git status` is clean after `ctl demo`); `TestSameSeedProducesIdenticalOutput` and `TestRunIsDeterministic`. |
| 3 | [Phase 1] Automated tests cover the core and material failure paths. | ✅ | `go test ./...` with no database: generator, contracts, canonical, matching (incl. determinism, decoys, idempotent rerun), money, authz, assist gates. `go test -p 1 -timeout 30m ./...` with Postgres: persistence, idempotency, structural constraints, SoD refusal, control-total hold, ledger fold, ranked queue, AI routes. |
| 4 | [Phase 1] Core operation does not depend on AI. | ✅ | `AI_PROVIDER=null` is the default; every test runs under it; `TestNoDatabaseDependency` proves the AI packages cannot reach a write path; every AI surface renders "AI disabled — deterministic mode". |
| 5 | [Phase 1] Monitoring, rollout and rollback are addressed. | ✅ | [OPERATIONS.md](OPERATIONS.md): `/metrics`, structured logs with `run_id`, alerting thresholds, staged rollout, ruleset-hash rollback, degraded mode. |
| 6 | [Phase 1] Required source volume and gate anomaly classes are generated and tested. | ✅ | 1 800 instructions / ~5 480 records per seed across three partners; all six Phase 1 classes and all four Phase 2 classes injected with counts in `data/seed-*/quality-report.json`; ingestion, canonical and match tests per class. |
| 7 | [Phase 1] Ground truth is isolated from reconciliation runtime. | ✅ | `truth/` is written by `cmd/gen` to a directory `ctl` has no flag to read; only `internal/evaluate` imports it; `ctl demo`'s pipeline steps never touch it. |
| 8 | [Phase 2] Exact, composite, timing, and unresolved outcomes are separated. | ✅ | `match_group.level ∈ {L1_EXACT, L2_COMPOSITE_REFERENCED, L2_COMPOSITE_UNREFERENCED, L4_PROBABLE}`, `recon_state ∈ {matched, pending, unresolved}`, reported as separate rows in the ledger and separate measures in the scorecard. |
| 9 | [Phase 2] Every unresolved INR value appears in the exception queue. | ✅ | Exception coverage 100 % on all three seeds (874/874, 864/864, 826/826); `TestSyncOpensExceptionsWithEveryRequiredField`. |
| 10 | [Phase 2] False-match count and INR exposure are reported. | ✅ | `false_match_exposure` in every scorecard: 0 records, ₹0.00 on A, B and C; `false-matches.jsonl` written (empty) per seed. |
| 11 | [Phase 2] Source lineage, audit, idempotency, and close result are reproducible. | ✅ | `ctl trace --id` round-trips to the source line; `ctl verify chain` and `verify full`; rerunning any stage writes nothing new (tested); `close_id` is derived from its inputs, so the same queue yields the same decision id (`TestCloseIsIdempotentSameInputsSameCloseID`). |
| 12 | [Phase 2] Scale assumptions, SLOs, consistency, and cost trade-offs are documented. | ✅ | [PHASE2-SCALE.md](PHASE2-SCALE.md) (10 M events/day, partitioning, SLO table, consistency model, cost with instance classes) and [PRIORITY.md](PRIORITY.md) (priority model at scale). |
| 13 | [Phase 2] Advanced matching or AI safeguards and evaluation are explained, if proposed. | ✅ with a stated regression | Level 4: [DECISION-LOG.md](DECISION-LOG.md) model-risk section, `docs/SCORECARDS.md` for what the cold run found. AI: [AI-DISCLOSURE.md](../AI-DISCLOSURE.md). |
| 14 | [Phase 2] Any implementation is measured separately from Phase 1. | ✅ | `scorecard.json` has disjoint `phase1` and `phase2` blocks; `L4_PROBABLE` is never counted in exact/composite/straight-through; the priority model ranks beside, never replaces, the Phase 1 band. |
| 15 | [Submission] Demo is no longer than 12 minutes and clearly separates both phases. | ⬜ not yet recorded | The script and the six live-modification rehearsals are below. Recording and the Drive link are the one item outstanding at the time of this commit; the README's demo section says so. |

## Brief §8 — automatic gate failures, each disproved

| Failure condition | Why it cannot happen here |
|---|---|
| A model or UI action can directly alter or invent a financial source event. | There is no route that writes `source_record` or `canonical_event.amount` — `TestNoRoutePermitsAWriteToFinancialSourceState` probes twelve plausible paths and requires 404 from the most privileged role. The AI packages have no dependency path to a database write (`TestNoDatabaseDependency`, checked by `go list -deps`). Level 4 writes only `match_proposal` below `accept_threshold`, and a proposal enters `match_member` only through `ConfirmProposal` by a named approver. |
| A false or low-confidence match is silently treated as reconciled. | L2 requires corroboration beyond arithmetic (`unreferenced_corroboration_max_fan_out`); an exact-but-uncorroborated sum surfaces as `POSSIBLE_COMPOSITE`, unresolved. Decoys: 0 of 54 accepted across three seeds. Level 4 is off by default; on, its accepts are tagged `L4_PROBABLE` everywhere and excluded from every Phase 1 figure; its proposals are not matches. |
| Unresolved value can disappear from totals or the exception queue. | The control equation `accepted = matched + pending + unresolved` is asserted per batch in count and INR after every run, with `unaccounted == 0` exactly, and snapshotted; `ctl verify full` re-derives it from `source_record`. Exception coverage is 100 % of unresolved value on every seed. The only orange on any screen is unaccounted money, and there is none. |
| Rerunning a batch duplicates results or changes financial outcomes without a configuration/version change. | Every id is derived, never allocated — `canonical_id`, `match_group_id`, `exception_id`, `close_id` — so a rerun is a no-op at every stage; tested at each (`TestRerunningAnUnchangedDirectoryChangesNothing`, `TestRerunningCanonicalizationIsANoOp`, `TestRerunOfReconciliationIsANoOp`, `TestSyncIsIdempotent`, `TestCloseIsIdempotentSameInputsSameCloseID`). A different ruleset hash is a different rule version, recorded on every row it decides. |
| The solution depends on real personal or customer data. | Every record is generated by `internal/generator` from a seed; no field is or resembles a real identifier; `customer_surrogate` is a one-way derivation. The users in `config/users.yaml` are published fixtures. The brief PDF is gitignored. |
| We cannot reproduce the dataset, result, or reported metrics. | `ctl demo --seed <x> --reset` reproduces feeds, ground truth, every stage, and the scorecard from a clean database; Seed A's committed scorecard was reproduced to the paise by the frozen binary before Seed B and C were run. |

## Brief §11 — the six live-modification requests, rehearsed

Each with the exact commands, so it can be done under time pressure.

1. **Change the random seed and regenerate the data.**
   ```bash
   sed -i 's/^seed: .*/seed: 20261001/' config/generator.seed-c.yaml   # or edit
   go run ./cmd/ctl demo --seed c --reset
   ```
   Different rows, same anomaly rates, a new `truth/seed-c` and a new
   scorecard — the fourth draw from the same distribution.

2. **Increase one anomaly rate and explain the resulting metrics.**
   ```bash
   # config/generator.seed-c.yaml: anomalies.amount_mismatch: 0.04 -> 0.10
   go run ./cmd/ctl demo --seed c --reset
   ```
   Expect: exact-match rate falls by roughly the added rate, unresolved and
   the `amount_or_allocation_mismatch`-bearing queue grow by the same
   count, false matches stay at zero (zero tolerance), control totals still
   balance (every record is still accounted for — as unresolved).

3. **Re-run the same batch and prove idempotency.**
   ```bash
   go run ./cmd/ctl ingest --dir data/seed-c --actor priya.ops    # 9 files seen, 9 already ingested
   go run ./cmd/ctl reconcile --actor priya.ops                    # 0 new groups, 0 transitions
   go run ./cmd/ctl exceptions sync --actor priya.ops             # 0 opened, N already open
   go run ./cmd/ctl verify chain                                   # same row count as before
   ```

4. **Change the timing window or close threshold through configuration.**
   ```bash
   # config/ruleset.baseline.yaml: reconciliation.grace_minutes: 120 -> 1440
   go run ./cmd/ctl ruleset activate --file config/ruleset.baseline.yaml --actor anita.fin
   go run ./cmd/ctl clock set --to 2026-09-28T19:00:00+05:30 --actor priya.ops   # inside the new grace
   go run ./cmd/ctl reconcile --actor priya.ops                                   # timing items now pending, not unresolved
   # config/close-policy.yaml: override_approval_threshold_inr: "100000.00" -> "10000.00"
   go run ./cmd/ctl exceptions override --id <id> --actor priya.ops --reason "…"  # now demands --approver
   ```
   No code change; the new ruleset hash appears on every row it decides.

5. **Trace one dashboard total to source records and match decisions.**
   Ledger view → a batch's `matched_inr` → `GET /api/ledger` is a
   `GROUP BY` over `canonical_event` joined to `match_member`; pick one
   `canonical_id` from the exception detail or the ledger and:
   ```bash
   go run ./cmd/ctl trace --id <canonical_id>          # the untouched source line and its hash
   psql … -c "select * from match_trace where subject_id = '<canonical_id>'"   # why each level decided
   go run ./cmd/ctl verify full --actor priya.ops       # the whole total, re-derived from source_record
   ```

6. **Explain the most damaging false match and how you would prevent it.**
   The decoy: a bank debit whose amount equals the sum of two or three
   *unrelated* instructions on the same partner-day. A sum-only composite
   matcher accepts it, marks three genuine instructions settled that were
   not, and the real settlements arrive later as unexplained duplicates —
   the queue then shows the wrong items and close proceeds on the wrong
   date. Prevented here by (a) requiring corroboration beyond arithmetic
   for unreferenced composites, and (b) candidate exclusion: instructions
   already matched at L1 are never offered to the composite search, so the
   decoy finds nothing. 0 of 54 decoys accepted across three seeds; a
   sum-only variant of the matcher would accept all 54.

## Demo script (≤ 12:00)

| Time | Show |
|---|---|
| 0:00–1:00 | The invariant (no outcome from arrival order or wall clock); Phase 1 gate vs Phase 2 stretch; three assumptions from `ASSUMPTIONS.md` (zero tolerance, bank identity, customer surrogate). |
| 1:00–2:00 | `ctl demo --seed c --reset` step 5: the generator, `data/seed-c/quality-report.json`. |
| 2:00–3:00 | Step 6: 9 files, 39 quarantined with reason codes, 27 sealed, control-total findings; Batches view. |
| 3:00–4:15 | Ledger view: exact vs composite rows; `ctl trace` one composite leg. |
| 4:15–5:15 | `ctl clock set` inside the grace window → a pending item with `expires_at`; advance the clock → unresolved with its `match_trace`. |
| 5:15–6:15 | A decoy: `match_trace` shows L2 declined, no eligible candidates; its exception, its owner, the `POSSIBLE_COMPOSITE` hint on an uncorroborated sum. |
| 6:15–7:15 | Audit view + `ctl verify chain`; rerun `ctl reconcile` → nothing new; `ctl close` → hold with blocking items and INR. |
| 7:15–8:00 | `docs/SCORECARDS.md`: three seeds, zero false matches; the limitations section, read aloud. |
| 8:00–10:30 | Phase 2: priority model (change a weight, reload the queue); partner trends; level 4 on Seed C — the regression the cold run found and the fix; `PHASE2-SCALE.md` trade-offs. |
| 10:30–12:00 | Degraded mode: `AI_PROVIDER=null` → every AI panel says so; `AI_PROVIDER=ollama` → narration with provenance, then a gated refusal in `/metrics`. Next production step: per-partition audit chains. |

## Clean-environment run

Performed from a fresh clone into a container with only Go and a network
route to the compose Postgres:

```bash
git clone <repo> /tmp/cct && cd /tmp/cct
docker compose up -d
go build ./... && go test ./...           # no database needed
go run ./cmd/ctl demo --seed a            # README steps only
```

Done — every package passes in the container, DB suites included, with
`-timeout 30m`. Result and caveats recorded in
[DECISION-LOG.md](DECISION-LOG.md) under the M14 honesty pass.
