# Architecture

Phase 1, as built (M0–M9). This is a description of what runs today, not an
aspiration — the Phase 2 scale design lives separately in
[PHASE2-SCALE.md](PHASE2-SCALE.md) precisely so the two are never confused.

## Shape

A single Go binary (`ctl`) that is simultaneously the CLI operators run and
the HTTP server that serves both the JSON API and the embedded React UI.
Two infrastructure dependencies, both optional in the sense that the system
degrades cleanly without the second: Postgres (required — it is the system
of record) and Redis (optional — the ingestion transport falls back to an
in-process channel).

```mermaid
flowchart TB
    subgraph clients["Operators"]
        cli["ctl (CLI)"]
        browser["Browser (React SPA, embedded)"]
    end

    subgraph binary["ctl — one Go binary"]
        httpapi["internal/httpapi\n(JSON API + embedded UI)"]
        authz["internal/authz\n(argon2id, JWT, roles)"]
        audit["internal/audit\n(hash-chained log)"]
        clock["internal/clock\n(simulated time)"]
        ruleset["internal/ruleset\n(versioned, hashed rules)"]

        subgraph pipeline["Reconciliation pipeline"]
            ingest["internal/ingest"]
            canonical["internal/canonical"]
            match["internal/match"]
            exception["internal/exception"]
        end

        evaluate["internal/evaluate\n(reads ground truth only)"]
        metrics["internal/metrics"]
    end

    subgraph deps["Infrastructure"]
        pg[("Postgres 16\n(system of record)")]
        redis[("Redis 7\n(optional transport)")]
    end

    subgraph files["Local files"]
        feeds["data/&lt;seed&gt;\n(partner feeds)"]
        truth["truth/&lt;seed&gt;\n(ground truth — read only by evaluate)"]
        reports["reports/\n(scorecards, run-metrics.json)"]
        config["config/*.yaml\n(rulesets, contracts, ownership, close policy)"]
    end

    cli --> ingest
    cli --> canonical
    cli --> match
    cli --> exception
    cli --> evaluate
    browser --> httpapi
    httpapi --> exception
    httpapi --> match
    httpapi --> audit

    ingest -->|reads| feeds
    ingest -->|optional queue| redis
    ingest --> pg
    canonical --> pg
    match --> pg
    exception --> pg
    evaluate -->|reads| truth
    evaluate --> pg
    evaluate -->|writes| reports
    metrics -->|writes| reports
    metrics --> pg

    ruleset -->|reads| config
    authz -->|reads| config

    audit --> pg
    clock --> pg
```

## The pipeline, in order

1. **Generate** (`ctl gen` / `cmd/gen`) — a deterministic synthetic dataset
   from a seed and a config file (`internal/generator`), with ground truth
   written to a *separate* directory the reconciliation pipeline never reads.
2. **Ingest** (`ctl ingest`, `internal/ingest`) — validates each partner file
   against its declared contract (`config/partners.yaml`), quarantines what
   cannot be used without discarding it, seals batches, and records
   declared-vs-received control totals.
3. **Canonicalise** (`ctl canonicalize`, `internal/canonical`) — normalises
   three source schemas into one canonical event per accepted source
   record, preserving lineage back to the untouched line.
4. **Reconcile** (`ctl reconcile`, `internal/match`) — deterministic exact
   and composite matching, the timing-difference state, and the control
   equation (`accepted = matched + pending + unresolved`) asserted per batch.
5. **Exception sync** (`ctl exceptions sync`, `internal/exception`) — opens
   an owned, prioritised exception for every unresolved canonical event and
   every batch whose control equation did not balance.
6. **Close** (`ctl close`, `internal/exception`) — a reproducible
   close-or-hold decision for a business date, blocked by any open exception
   and never overridable for a control-total mismatch.
7. **Evaluate** (`ctl evaluate`, `internal/evaluate`) — the only code path
   that reads ground truth; scores the live database against it.

Every step writes an audit row in the same transaction as the state change
it records (`internal/audit`), reads the simulated clock rather than the
wall clock for any financial timing decision (`internal/clock`), and runs
under an explicitly versioned, hashed ruleset (`internal/ruleset`) — so "same
inputs, same configuration, same seed, same rule version" is a property a
reviewer can actually re-derive, not a claim in this document.

## Data model, one screen

```mermaid
erDiagram
    source_batch ||--o{ source_record : contains
    source_record ||--o| canonical_event : normalises_to
    canonical_event ||--o{ match_member : "may join"
    match_group ||--o{ match_member : has
    canonical_event ||--o{ exception_member : "may be claimed by"
    exception ||--o{ exception_member : claims
    exception ||--o{ exception_comment : has
    exception ||--o{ close_blocking_item : "may block"
    close_run ||--o{ close_blocking_item : names
    audit_log }o--|| canonical_event : "records transitions of"
```

`canonical_event.recon_state` is the single authoritative reconciliation
state (D5) — every control total downstream folds over this column, never
reconstructs it from the match tables. `audit_log` is a separate,
append-only, hash-chained ledger of every transition anything in this system
ever made; it is not a duplicate of current state, it is the thing current
state can be independently re-derived from and checked against
(`ctl verify full`).

## Why one binary

A single Go binary that embeds its own UI (`go:embed`) is what lets brief §1
"run the solution from a clean environment" mean exactly that: `go build`,
`docker compose up -d`, `ctl migrate`, `ctl serve` — no Node toolchain, no
second deployable, no service mesh to misconfigure for an individual
assessment. The Phase 2 scale design is where that changes, deliberately and
explicitly, once a single process actually is the constraint.

## Known limitation, named rather than hidden

The audit chain (`internal/audit`) is a single global chain serialised behind
one Postgres advisory lock. That is correct and sufficient at this scale —
and it is the first thing [PHASE2-SCALE.md](PHASE2-SCALE.md) replaces, with
per-partition chains and a daily Merkle root, because it is the one component
in this design that does not horizontally scale as drawn.
