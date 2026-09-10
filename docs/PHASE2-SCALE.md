# Phase 2 scale design — 10M events/day

Mandatory design note per brief §10, even though no Phase 2 code beyond M11's
probable matching is built. This describes the system Phase 1's architecture
would become at ten million source events a day, not the system as it stands
today (see [ARCHITECTURE.md](ARCHITECTURE.md) for that).

## Load shape

10,000,000 events/day averages to **~116 events/second**, but co-lending
traffic is not uniform: originator instructions and bank settlement files
arrive in batch windows (morning disbursement run, end-of-day settlement
file, overnight LMS reconciliation feed, and a smaller intraday top-up), so
the honest design number is a **peak of ~2,000 events/second** across four
ingestion windows, not the average. Sizing for the average and hoping the
peak is absorbed by client-side buffering is how a Phase 1 architecture
quietly becomes a Phase 2 incident.

| | Average | Peak (4 windows/day) |
|---|---|---|
| Events/second | ~116 | ~2,000 |
| Records/day | 10,000,000 | — |

## Component boundaries

```mermaid
flowchart LR
    partners["Partner feeds\n(SFTP / API push)"] --> kafka[("Kafka\npartitioned by\nhash(partner_code, partner_loan_ref)")]
    kafka --> ingestors["Ingest workers\n(horizontally scaled,\nstateless)"]
    ingestors --> pgw["Postgres\n(range-partitioned by business_date)"]
    ingestors --> chain["Per-partition audit chains\n+ daily Merkle root"]
    pgw --> matchers["Match workers\n(partition-local, one per\nbusiness_date x partner shard)"]
    matchers --> pgw
    matchers --> exqueue["Exception queue\n(same Postgres, same schema)"]
    exqueue --> api["API layer\n(stateless, horizontally scaled)"]
    api --> ui["Operator UI"]
    chain --> globalchain["Global chain\n(daily Merkle roots only)"]
```

## Partitioning

- **Kafka**, partitioned by `hash(partner_code, partner_loan_ref)`. Every
  event for one loan lands in the same partition, so **per-loan ordering is
  guaranteed by the transport** without needing a single global order —
  which matters because this system's invariant is "no financial outcome
  depends on message arrival order," and a partition key that does not
  co-locate a loan's events would force that ordering guarantee to be
  rebuilt in application code instead.
- **Postgres**, range-partitioned on `business_date`. Reconciliation is
  fundamentally a per-business-date operation (the M5 control equation is
  evaluated per batch, per business date); partitioning on it means a
  matching run only ever touches the partitions its business dates cover,
  and old partitions can be detached to cold storage without touching live
  ones.
- **Matching**, partition-local: one match worker per (business_date,
  partner shard) pair, each reading only its own partition. This is the
  direct extension of M5's `window_days` config — Phase 1 already treats the
  candidate pool as bounded per date/partner; Phase 2 just runs that bound in
  parallel instead of in one process.

## SLOs

| Path | Target | Rationale |
|---|---|---|
| Ingest → durably stored | p99 < 5s | Partner feeds are batch files, not a live payment path; seconds, not milliseconds, is the right budget. |
| Ingest → canonicalised | p99 < 30s | One hop, bounded work per record. |
| Canonicalised → matched or queued | p99 < 5 min | Matching runs per partition; 5 minutes covers a full partition sweep even under peak load. |
| Exception queue read (API) | p99 < 300ms | Operator-facing; must feel interactive. |
| Close decision | p99 < 2s for a business date with ≤ 100k events | Bounded by the blocking-exception query, which is indexed on `(business_date, status)`. |

## Consistency model

**Close reads only the strongly consistent path, never a cache.** The close
decision is the one output in this system that gates an irreversible business
action (a business date is treated as settled); it queries Postgres directly,
inside a transaction, the same way M6's `exception.Close` does today. Every
other read in this design (the ledger, the exception queue list, metrics) may
read a replica with bounded staleness (target: < 5s lag), because being a few
seconds stale on a dashboard is a UX property, not a correctness one — and
the moment a number feeds a close decision it stops being "a dashboard
number" and starts needing the guarantee close already has today.

Matching itself stays single-writer per partition (one match worker owns
each (business_date, partner-shard) partition at a time, coordinated via a
Postgres advisory lock scoped to the partition rather than the whole table)
— this is the direct extension of what `internal/match`'s existing chain
lock already does at global scope, narrowed to partition scope so it stops
serialising unrelated partitions against each other.

## Shadow-mode rollout

A new rule version is never activated directly against production traffic.
It runs in **shadow mode** first: the same ingested events are matched under
both the current active ruleset and the candidate one, candidate results are
written to a parallel `match_group_shadow` table (never `match_group`
itself, so shadow results cannot contaminate a real close decision), and a
comparison job reports every case where the candidate would have produced a
different match outcome. Only after a defined shadow window (proposed: one
full business-date cycle, so every timing-window edge case is exercised at
least once) with zero unexplained divergence does `ctl ruleset activate`
promote the candidate to active — the same command Phase 1 already has,
unchanged.

## Rollback

Unchanged from Phase 1's actual mechanism (see
[OPERATIONS.md](OPERATIONS.md) §4): **reactivate a prior ruleset version and
rerun**, never restore a backup. At this scale that property becomes more
valuable, not less — a backup restore across a partitioned, multi-terabyte
Postgres cluster is a multi-hour operation with its own failure modes; a
ruleset reactivation is a single audited row change followed by a rerun that
touches only the partitions the affected business dates cover.

## The audit chain, at scale

Named as an identified limitation in [ARCHITECTURE.md](ARCHITECTURE.md), not
discovered here for the first time: a single global hash chain serialised
behind one Postgres advisory lock caps throughput far below 2,000
events/second — every write in the entire system contends for the same lock.

**Fix: per-partition chains with a daily Merkle root.** Each Postgres
partition (i.e., each business date) gets its own hash chain, written under
its own advisory lock, so writes to different business dates never contend.
Once a business date's partition is closed for the day, its chain's final
hash — together with every other partition closed that day — is folded into
a **daily Merkle root**, which is itself appended to one small, low-volume
global chain. `ctl verify chain` becomes two checks: verify a partition's
local chain (cheap, parallelisable across partitions), and verify that
partition's final hash is included in its day's Merkle root, which is itself
in the global chain (a Merkle proof, not a linear walk). The global chain
stays at "one row per business date across the whole system" — far below any
throughput ceiling — while the property this system is actually built to
guarantee (any single row's tampering is detectable, and the first tampered
row is nameable) is unchanged.

## Cost model

Illustrative, AWS list pricing, us-east-1, on-demand (a real deployment would
use committed-use discounts — this is a defensible order of magnitude, not a
quote):

| Component | Instance class | Count | Monthly (approx.) |
|---|---|---|---|
| Postgres (primary, partitioned) | `db.r6g.2xlarge` (8 vCPU, 64GB) | 1 | ~$920 |
| Postgres (read replica) | `db.r6g.xlarge` (4 vCPU, 32GB) | 2 | ~$920 |
| Kafka (MSK) | `kafka.m5.large` broker | 3 | ~$620 |
| Ingest workers | `c6g.large` (2 vCPU) | 4 (autoscale 2–8) | ~$220 |
| Match workers | `c6g.xlarge` (4 vCPU) | 8 (partition-bound) | ~$880 |
| API layer | `c6g.large` | 3 (autoscale 2–6) | ~$165 |
| Object storage (cold partitions, source archive) | S3 Standard-IA | ~2TB/mo growth | ~$25 |
| **Total** | | | **~$3,750/month** |

At 10M events/day (~300M/month), that is **roughly $0.0000125 per event**
end to end — dominated by the two always-on stateful components (Postgres,
Kafka), which is exactly where a design should put its fixed cost: the
stateless workers scale down to near-zero outside the four daily ingestion
windows.
