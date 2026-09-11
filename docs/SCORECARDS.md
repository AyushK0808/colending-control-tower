# Scorecards — Seed A, Seed B, Seed C

Three seeds, one frozen binary (`git tag v1.0.0-freeze`), the same
generator configuration except `seed` and `business_dates`, the same
ruleset (`config/ruleset.baseline.yaml`), the same command
(`ctl demo --seed <x> --reset`), the same clock convention (last business
date + 11 days, 04:00 UTC, so every timing window is final).

- **Seed A** (`20260914`, 14–16 Sept) — the tuning seed. Every rule was
  written against it.
- **Seed B** (`20260915`, 21–23 Sept) — the fresh evaluation seed, brief §9:
  generated after Seed A's scorecard was committed, never used to tune.
- **Seed C** (`20260922`, 28–30 Sept) — the held-out cold-run seed, brief
  §13 / M14: generated for the first time after the freeze tag, run once.

The JSON these tables are read from is committed under
`reports/eval-seed-{a,b,c}/` (`scorecard.json`, `confusion-matrix.json`).
Regenerate any of them with `ctl demo --seed <x> --reset`.

## Phase 1 — brief §9 measures

| Measure | Seed A | Seed B | Seed C |
|---|---|---|---|
| Source records generated | 5 476 | 5 471 | 5 489 |
| Accepted / quarantined | 5 444 / 32 | 5 445 / 26 | 5 450 / 39 |
| Exact-match rate (L1) | 4 240 rec · ₹1,056.30 cr · 77.9 % | 4 249 rec · ₹1,064.87 cr · 78.0 % | 4 290 rec · ₹1,064.87 cr · 78.7 % |
| Composite-match rate (L2) | 330 rec · ₹72.95 cr · 6.06 % | 332 rec · ₹64.48 cr · 6.10 % | 334 rec · ₹60.77 cr · 6.13 % |
| **False-match exposure** | **0 rec · ₹0.00** | **0 rec · ₹0.00** | **0 rec · ₹0.00** |
| Exception coverage | 100 % | 100 % | 100 % |
| Straight-through rate | 83.9 % | 84.1 % | 84.8 % |
| Control-total integrity | 27/27 balanced · ₹0.00 unaccounted | 27/27 · ₹0.00 | 27/27 · ₹0.00 |
| Unresolved events → exceptions | 874 → 874 | 864 → 864 | 826 → 826 |
| Close-or-hold (3 dates) | hold · hold · hold | hold · hold · hold | hold · hold · hold |
| Audit chain | intact | intact (4 601 rows) | intact (4 644 rows) |
| Decoy sum-matches accepted | 0 of 18 | 0 of 18 | 0 of 18 |

*Rates are of accepted records. INR in crore for readability; the JSON
carries exact paise.*

**Reading.** Nothing regressed from A to B to C. Every figure moves by
under a point, in the direction the generator's random draw explains
(Seed C injected slightly fewer status and timing anomalies, so a slightly
larger share matched exactly). False matches stayed at zero across all
three, which is the number the brief's gate actually turns on, and the
control equation balanced every batch of every seed with nothing
unaccounted.

## Confusion matrix — canonical events by ground-truth class

What happened to the events of each injected anomaly class (rows) under
the deterministic engine (columns). The class is attributed by
`business_event_id`; see the limitation below.

| Ground-truth class | Seed A | Seed B | Seed C |
|---|---|---|---|
| `amount_mismatch` | 195 unresolved | 168 unresolved | 159 unresolved |
| `status_mismatch` | 147 unresolved | 147 unresolved | 111 unresolved |
| `timing_difference` | 198 unresolved | 186 unresolved | 153 unresolved |
| `missing` | 122 unresolved | 142 unresolved | 134 unresolved |
| `reference_mismatch` | 82 unresolved | 96 unresolved | 118 unresolved |
| `duplicate` | 177 matched · 59 unresolved | 141 matched · 47 unresolved | 186 matched · 62 unresolved |
| `decoy_sum_match` | 18 unresolved | 18 unresolved | 18 unresolved |
| `composite_match` | 156 matched | 167 matched | 169 matched |
| `schema_drift` | 64 matched | 52 matched | 78 matched |

Two rows need explaining, because "matched" against an anomaly class looks
wrong until you see what was matched:

- **`duplicate` → matched.** A duplicate business event ships the *original*
  three-way event plus one extra copy. The original's legs match at L1
  exactly as they should; the extra copy carries a `-DUP` suffixed
  reference, gets no `business_event_id`, and lands unresolved with a
  `DUPLICATE_BUSINESS_EVENT` finding at ingestion. The matched count is the
  originals. Not one duplicate copy was matched — false matches are zero.
- **`schema_drift` → matched.** The drift injector changes a field's
  *representation* (a renamed column, a different timestamp format) on a
  record whose *content* is still correct. Ingestion records a
  `SCHEMA_DRIFT` finding, canonicalisation normalises it, and the event
  matches on its merits. Where drift makes a record unparseable it is
  quarantined instead, and its counterparts show up under `missing`.

`timing_difference` reads "unresolved" rather than "pending" because the
clock convention puts every run 11 days past the last cut-off: every
timing window has expired. The Phase 1 pending state is exercised by
`TestPendingBeforeExpiryUnresolvedAfter` and `TestTimingItemTransitionsPendingToUnresolvedAcrossClockAdvance` and by moving the clock in the
demo, not by these scorecards.

## Phase 2 block

| Measure | Seed A | Seed B | Seed C |
|---|---|---|---|
| Probable-match precision / recall | null | null | null (see below) |
| Classification quality | confusion matrix above; scalar `null` | same | same |
| Time to detect | null | null | null |
| Performance: total dataset / run time / peak memory | 18 093 rows · 29.4 s · 125 MiB | 18 071 · 27.6 s · 125 MiB | 18 028 · 28.2 s · 125 MiB |

`null` here means *not measured*, never *zero*, and each has a reason:

- **Probable-match precision/recall** are `null` because level 4 is
  disabled in the baseline ruleset, by design. See the next section for
  what happened when it was enabled on Seed C.
- **Classification quality** is reported as the confusion matrix and not
  collapsed to one number: the engine's classification vocabulary
  (`internal/exception.Classification`) and the generator's anomaly
  vocabulary are deliberately different, and a scalar accuracy over a
  forced mapping between them would be a number that meant less than the
  table.
- **Time to detect** is `null` because the clock convention moves time in
  one 11-day jump; the interval between an anomaly's business time and
  `first_seen` is then an artefact of the convention, not a measurement.
  Measuring it needs a run that advances the clock hour by hour through
  the cut-off, which `ctl clock advance` supports and the demo script does.
- **Performance** is real: 7 stage commands per seed, `run_metrics` rows and
  `reports/run-metrics.json`, on `go1.26.0 windows/amd64, 12 CPU(s)`.

## Seed C with level 4 enabled — a regression, found by the cold run

After the three frozen scorecards, the level-4 ruleset variant
(`config/ruleset.level4-enabled.yaml`, identical to the baseline except
`matching.level4.enabled: true`) was activated on the Seed C database and
reconciliation was re-run, then re-evaluated
(`reports/eval-seed-c-level4/`). Two results:

1. **Every Phase 1 figure was bit-identical** — 4 290 / 334 / 0 / 100 % /
   84.8 % / 27 of 27. The M11 gate held on a live seed.
2. **Level 4 did nothing.** All nine `(partner, business_date)` partitions
   held 66–111 unresolved candidates, and `level4MaxPartitionSize` — a
   *code constant* of 60 in `internal/match/level4.go`, sized before the
   level had ever run against a full seed — skipped every one of them,
   reporting it honestly under `skipped partitions`. Zero proposals, zero
   acceptances, precision and recall still `null`.

So the "bit-identical" result in (1) is trivially true for this run, and
the model-risk story in `DECISION-LOG.md` is, as of the freeze,
a story about a level that is inert on realistic data. That is a real
regression in Phase 2 scope discovered exactly where M14 says to look for
one, and it is recorded here rather than tidied away.

**Diagnosis.** The guard is right in kind — level 4's pairwise search is
quadratic in the partition and must be bounded — and wrong in two ways: it
is a constant rather than a ruleset value, so raising it is a code change
instead of an audited activation; and 60 is below the ordinary unresolved
population of one partner-day after a run with the clock past every
cut-off (~90 here). A bound of 200 costs at most ~20 000 cheap feature
evaluations per partition.

**What was done about it.** Nothing under the freeze; the three
scorecards above are from the frozen binary. The fix — the bound as
`matching.level4.max_partition_candidates` in the ruleset, defaulting to
200, with the M11 tests unchanged — is the one post-freeze code commit in
this repository, clearly labelled, and the re-measured Seed C figures
under it are appended below.

### Seed C with level 4 enabled, after the fixes (post-freeze) — measured

Two labelled post-freeze commits followed. The first made the bound a
ruleset value (`matching.level4.max_partition_candidates`, default 200)
and raised declared control-total breaks as exceptions. Re-running level 4
on Seed C under it produced *real* numbers, and they exposed three more
problems, which the second commit fixed:

| Seed C, level 4 on | First re-run (bound fixed) | Second re-run (+ amount gate, evaluator fixed) |
|---|---|---|
| Partitions skipped | 0 of 9 | 0 of 9 |
| Exact / composite (Phase 1) | 4 290 / 334 — identical | 4 290 / 334 — identical |
| False matches (Phase 1 measure, L1/L2) | 0 | 0 |
| **Straight-through (Phase 1)** | **94.8 %** ← contaminated | 84.8 % — identical |
| **Exception coverage (Phase 1)** | **295.5 %** ← contaminated | 100 % — identical |
| `L4_PROBABLE` auto-accepted groups | 270 | 223 |
| … of which pair two *different* business events | **3** — false matches at score ≥ 0.86 | **0** |
| … of which pair a labelled event with an unlabelled bank leg | 53 | 53 |
| … of which had **unequal amounts** | **47** (54 `amount_mismatch` events among them) | 0 — gated |
| Auto-accept precision, labelled pairs | 0.986 (214 of 217) | **1.000** (170 of 170) |
| Proposals pending an approver | 677 (an event could appear in several) | 144 (one per event) |
| Blended precision / recall (all L4 pairs) | 0.226 / 0.318 | 0.583 / 0.318 |
| Open exceptions on events level 4 matched | not measured | **446 · ₹114.16 cr** — see below |

What the first re-run found, and what changed:

1. **Level 4 auto-reconciled amount mismatches.** 54 pairs whose ground
   truth is `amount_mismatch` — the same business event, a bank leg ₹10 or
   ₹500 off — scored above 0.85 and were auto-accepted, because
   `amount_delta_scaled` is `|Δ| / amount` and a ₹10 delta on ₹1 lakh is
   0.0001: invisible to the model. That is precisely brief §8's "a
   low-confidence match is silently treated as reconciled", one level
   removed. Fixed by a deterministic policy gate in `runLevel4`: a pair
   with unequal amounts may be *proposed*, never auto-accepted, whatever
   its score (`TestLevel4NeverAutoAcceptsUnequalAmounts`). The 3 genuine
   cross-event false matches were all unequal-amount pairs; the gate
   removed them too.
2. **Two Phase 1 measures were contaminated by level 4 in the evaluator.**
   Straight-through counted every `recon_state = matched` row, L4 included
   (84.8 % → 94.8 %); exception coverage summed every open exception
   including the 540 whose events level 4 had just matched (→ 295 %). The
   M11 toggle test only ever checked exact/composite *counts*, so it could
   not catch this. Fixed: straight-through counts L1/L2 only; coverage
   counts only exceptions on still-unresolved events. Both now hold at
   84.8 % / 100 % with level 4 on — the bit-identical property, for every
   Phase 1 figure, on a live seed with level 4 actually doing something.
3. **One event could be proposed several times** (677 proposals over ~290
   events). A proposed pair now claims both events, like an accepted one:
   one proposal per event, 144 in all.

The 53 unlabelled-side pairs are a bank leg with no `business_event_id`
(a `-STALE` or `-DUP` reference) paired with an unresolved instruction of
the same partner, day and amount. Ground truth cannot adjudicate them —
that is the labelling gap below — so they are excluded from the precision
figure, not counted as correct. Their count is consistent with Seed C's 59
`reference_mismatch` injections, which is the case level 4 exists for.

**A gap that is now measured, not fixed: open exceptions on matched
events.** After level 4 accepted 223 groups, 446 exceptions worth
₹114.16 cr stayed `open` on events that are now `matched`. This is the
designed behaviour for a late arrival — an operator closes the exception
with the match as evidence (`ASSUMPTIONS.md`, late-arrival policy) — but
at 446 rows it is a queue full of stale work, and nothing in the queue
view says "this one's event has since matched". It is reported in the
scorecard's `phase2.level4.open_exceptions_on_matched_events` and belongs
at the top of the next-work list: a sync-time transition to a
`superseded_by_match` status, audited, never a silent close.

## Regression 2 — declared control-total breaks never became exceptions

Also found by the cold run, while reading the confusion matrix against
the quality report: the generator injects six `control_total_mismatch`
batches per seed, ingestion flags all six (`source_batch.control_total_ok =
false`), and `exceptions sync` opened **0** control-total exceptions on
every seed. The class was derived only from the control-*equation*
snapshot, which balances by construction. So the one class the ownership
table marks non-overridable — the one meant to hold a date closed until
Finance looks — was never raised for the case brief §4 describes. No date
closed wrongly on any seed (every date held for other reasons), but a
worked-down queue would have let one through.

**Fixed and re-measured.** `exceptions sync` on Seed C now opens 832
exceptions: 826 for unresolved events plus **6 `control_total_mismatch`**,
`overridable = false`, with declared and received totals as evidence; each
date's hold names them (254 / 278 / 287 blocking, up from 253 / 275 / 285).
Every other figure on the Seed C scorecard is unchanged.

## Measurement limitations, stated

- **Bank-side records without a business event are counted but not
  labelled.** 71 / 78 / 89 unresolved events per seed (A / B / C) carry no
  `business_event_id` by construction — orphan reversals, bank legs with a
  `-DUP` or `-STALE` reference, decoy legs — because
  `docs/ASSUMPTIONS.md` refuses to guess an identity for them. They are in
  the exception queue (coverage is 100 % of *all* unresolved value) and in
  the false-match check, but the confusion matrix attributes class by
  business event and so cannot place them in a row. The
  `reference_mismatch` and `duplicate` rows therefore count the
  originator/LMS side of each anomaly, not both sides. Fixing this means
  the generator writing ground truth per *source record* as well as per
  business event; it does not change any Phase 1 figure.
- **The seeds are three draws from one distribution.** The anomaly rates,
  the composite shapes and the decoy construction are the same across A, B
  and C. Stability across them says the rules are not over-fitted to Seed
  A's particular rows; it does not say they would survive a different
  *kind* of partner — a bank that echoes references inconsistently, say.
  The generator config is where that experiment lives (`ctl demo` on a
  fourth config), and it has not been run.
- **Straight-through rate counts the deterministic levels only.** L4 is
  reported separately by construction; enabling it never raises this
  figure.
