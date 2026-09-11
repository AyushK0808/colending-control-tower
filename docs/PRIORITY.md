# Prioritisation model and partner trends

Brief §7 "Prioritisation and portfolio insight", Phase 2 (M13). What the
model is, why it is shaped this way, and how it behaves at scale — the
last of which §7 asks for explicitly.

## The model

The exception queue is ordered by a weighted sum over exactly the six
factors the brief names. Each factor's raw observation is scaled into
`[0,1]` by a stated rule, multiplied by a weight, and summed:

```
score = Σ  weight[f] × scaled[f]      for f in
        { value, age, customer_impact, close_dependency, recurrence, regulatory_relevance }
```

Everything on the right-hand side lives in [`config/priority.yaml`](../config/priority.yaml)
— the weights, the scaling caps, the two per-classification tables — and
the file is hashed, with the hash returned beside every ranked list, so an
order is reproducible from exactly the weights that produced it. The code
(`internal/priority`) is a pure function from config and inputs to a
score; it holds no database handle and cannot change an amount, a state,
or a close decision. Priority is the order people work in, not what the
numbers are.

| Factor | Raw observation | Scaling rule |
|---|---|---|
| `value` | absolute INR exposure | `min(1, |amount| / value_cap_inr)` |
| `age` | hours since `detected_at` on the simulated clock | `min(1, hours / age_cap_hours)`, floored at `sla_breach_floor` once past `sla_due_at` |
| `customer_impact` | classification | table lookup, `[0,1]` |
| `close_dependency` | status vs close policy, and `overridable` | blocking and not overridable → 1.0; blocking and overridable → 0.5; released → 0 |
| `recurrence` | count of this `(partner, classification)` pair, all time, any status | `min(1, (n − 1) / recurrence_cap)`; the first occurrence is 0 |
| `regulatory_relevance` | classification | table lookup, `[0,1]` |

The two tables are judgements — which breaks reach a borrower, which bear
on a reporting obligation — and they are deliberately in a file a reviewer
can argue with rather than derived by code that would only encode the
same judgement less visibly.

## The explanation

Every ranked row carries its breakdown: for each factor, the raw
observation, the scaled value, the weight, and the product. The API returns
it (`GET /api/exceptions/ranked`), the CLI prints it
(`ctl exceptions list --explain`), and the detail panel shows it as a table.

"Why is this one above that one" is a subtraction of two such breakdowns:
`GET /api/exceptions/compare?a=…&b=…` and `ctl exceptions explain --a … --b …`
return the score difference decomposed by factor, largest driver first,
with a one-sentence summary that names it. The comparison does not assume
`a` outranks `b`; if it does not, the delta is negative and the sentence
says "ranks below".

**Exit gate, checked.** `TestChangingOneWeightReordersTheQueueWithNoCodeChange`
scores two exceptions under the committed file, edits one weight in
memory (`value: 0.30` → `0.02`), scores them again with the same code, and
asserts the order flips and the explanation's top driver changes.
`TestRankedQueueReordersOnWeightChangeAndReconcilesToTrends` does the same
over real generated data against the database, and additionally asserts
every adjacent pair in the ranked queue explains itself in the direction
the queue shows.

The Phase 1 priority band (`low` / `medium` / `high`, from
`internal/exception.priorityFor`) is still on every row, unchanged. The
model ranks beside it, never replaces it — the brief's separation rule.

## Partner trends

`GET /api/trends/partners`, `ctl trends`, and the "Partner trends" view
answer brief §2's partner-management question: which partner or integration
repeatedly creates exceptions, in which class, over which business dates.

It is one `GROUP BY partner_code, classification, business_date, status`
and a fold in Go — no model, no sampling — so every figure reconciles
exactly to the exception queue it summarises, and the DB test asserts that
the per-classification and per-date series both sum to each partner's
total and that "open" agrees with the close policy's blocking statuses. A
classification a partner has produced three or more times is flagged as a
repeat: a pattern to raise with the partner rather than an incident to work
one row at a time. M12's deterministic clustering groups on the same
`(partner, classification)` axis, so the two views agree by construction.

## Behaviour at scale

§7 asks how the priority model behaves at scale. Honestly:

**Cost.** Scoring is O(n) in the queue size with a small constant — six
multiplications per row — and the recurrence counts are one `GROUP BY` over
the exception table. `ListRanked` scores the whole matching set in memory
and only then applies a limit, because the highest-priority exception is
very often not a recently detected one (an SLA breach is old by
definition), so ranking a recency-truncated page would be wrong. At Phase 1
volume (hundreds of rows) this is sub-millisecond. At Phase 2 volume —
[PHASE2-SCALE.md](PHASE2-SCALE.md)'s 10M events/day, which at the observed
exception rates is on the order of 10⁴–10⁵ open exceptions — an in-memory
sort of that many rows on every page view is still tens of milliseconds,
but the `GROUP BY` for recurrence and the full-table read become the cost.

**What changes.** Three things, in order, none of which changes the model:

1. **Materialise the score.** Score on write (at `exceptions sync`, and on
   every status transition) into an indexed column alongside the config
   hash that produced it, and page from the index. The score is a pure
   function of the row plus the recurrence count, so this is a cache with a
   known invalidation rule: a config change re-scores everything, which is
   a batch job that runs once per activation, not on every read.
2. **Keep recurrence as a counter.** `(partner, classification) → count`
   is a materialised aggregate maintained in the same transaction as the
   exception insert — the same "no transition, no state change" discipline
   the audit chain already imposes — rather than a `GROUP BY` on read.
3. **Age drifts; re-rank on the clock, not on the read.** `age` is the only
   factor that changes without a write. At scale, re-score on a schedule
   (each simulated hour, say) rather than per request; the queue is then
   at most one tick stale on age alone, which is a stated, bounded error
   rather than an unbounded read cost.

**What does not change.** The explanation stays a subtraction of two
stored breakdowns; the config stays a hashed file; a weight change still
re-orders the queue with no code change — it just does so through a
re-score job rather than the next page load, and the job's completion is
what the UI would show as "ranked under config `abc123…`".

**What would be wrong at scale.** Letting the model learn. A learned
priority — one that watched which exceptions operators resolved first and
weighted toward those — would encode the team's habits, including the
habit of leaving hard ones for last, and would stop being explainable as a
table of six weights a reviewer can read. The brief asks for transparent
and configurable; that is a constraint on the model class, not just on the
presentation.
