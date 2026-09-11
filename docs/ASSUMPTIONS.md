# Assumptions

Stated explicitly, per the brief's own clarification policy: where the brief
is ambiguous, state the assumption and make it configurable rather than
picking silently.

---

## Customer surrogate (delta D7)

**Ambiguity.** Brief §5 requires a `customer_surrogate` in the canonical
model. None of the three source contracts (originator, LMS, bank) requires
any field that names a customer directly — there is no `customer_id` or
equivalent anywhere in the format matrix.

**Assumption.** A customer is identified, for this build, by the pair
`(partner_code, partner_loan_ref)` — the same partner's own loan reference is
treated as a stable proxy for "the same customer, transacting with the same
partner." This is almost certainly wrong in general (a customer can hold more
than one loan reference with a partner, and a real system would resolve this
against KYC data no synthetic feed here carries), but it is a defensible,
declared stand-in that lets every downstream feature that references a
customer surrogate — masking, grouping, partner-trend analysis — actually
function against synthetic data.

**Made configurable, not hard-coded.** The derivation inputs live in
`config/ruleset.baseline.yaml` under `canonical.customer_key_fields`, not in
Go code:

```yaml
canonical:
  customer_key_fields: ["partner_code", "partner_loan_ref"]
```

Because this is a ruleset value, it is hashed and versioned like every other
financial rule, and a reviewer disagreeing with the assumption can supply a
different key without a code change — the derivation function
(`internal/canonical.customerSurrogate`) accepts a fixed, closed set of
canonical field names (`partner_code`, `partner_loan_ref`, `business_event_id`,
`counterparty_ref`, `currency`) rather than arbitrary raw field names, so a
config edit cannot reach back into a partner's wire format.

**Derivation.**

```
customer_surrogate = base32(sha256(field_1 || "|" || field_2 || … ))[:20]
```

**What happens when a component is missing.** The bank feed, for instance,
carries no `partner_loan_ref` of its own — only `linked_instruction_reference`,
which is optional and sometimes absent by construction (an unreferenced
split, a decoy). A record missing any configured key component gets **no
surrogate at all**, stored as SQL `NULL`. Deriving a surrogate from a partial
key was considered and rejected: it would give every bank record with no
loan reference the same surrogate, silently merging unrelated customers —
strictly worse than an empty column, and a failure mode a reviewer would have
to notice by cross-checking rather than by reading the schema.

**Masking (delta D8).** Brief §8 asks for masking of sensitive fields, and
synthetic data alone satisfies only the "use only synthetic data" half of
that sentence. `customer_surrogate` is masked in the UI by default
(`abc1…9fz`) and revealed only behind an audited action — cheap to build, and
it demonstrates the control rather than arguing the requirement is moot
because the data is synthetic.

---

## Currency scope

**Assumption.** The system is scoped to a single currency, INR, matching
every partner contract and every generated record. A row in any other
currency is quarantined (`CURRENCY_NOT_SUPPORTED`) rather than converted —
there is no exchange rate anywhere in this system, and inventing one silently
would be the worst kind of helpfulness for a reconciliation product.

---

## Business event identity for the bank feed

**Ambiguity.** The bank/settlement feed carries no loan reference of its
own — nothing that independently names the business event a debit belongs
to. Its only link to the rest of the world is
`linked_instruction_reference`, an optional field the bank is asked to echo
back from the originator's own instruction reference.

**Assumption.** A bank record's `business_event_id` is recovered **only**
from a well-formed instruction reference (`INS-<20-char base32 id>`) that it
echoes back. A reference that is absent, truncated, or carries a suffix (the
generator's duplicate injector appends `-DUP`; the reference-mismatch
injector appends `-STALE`) yields **no business event id at all** — never a
best-effort guess. This is deliberate: a bank row assigned a confident and
wrong identity would reach the matcher looking resolved when it is not,
whereas a bank row with no identity reaches the matcher as something to be
resolved on evidence (amount, timing, corroborating signals), which is what
the M5 composite matcher exists to do.

---

## The brief §5 list, item by item

Brief §5 names six assumptions that must be documented. Each is stated
here with where it is configured, so a reviewer who disagrees can change
it without a code change.

### Authoritative source for each event type and status

No source overrides another automatically. Each is authoritative for one
question, and disagreement between them is an exception, never a silent
resolution:

| Question | Authoritative source | Where it is used |
|---|---|---|
| Was a disbursement *instructed*, and for how much? | Originator | L1/L2 anchor on the originator's amount; a bank leg without an instruction is `missing_or_malformed_partner_event` or, with no reference at all, unresolved |
| Was it *booked* on the loan? | LMS | Optional at L1 (a partner may book later); disagreement in amount is an exception |
| Did *money move*, and was it *reversed*? | Bank / settlement | The bank leg is required for any match; a bank `REVERSED` with no original is `orphan_reversal` |
| What is the *status*? | Each source's own, mapped through `canonical.status_map` in the ruleset | Kept verbatim beside the canonical status; an unmapped value becomes `UNKNOWN`, never `SUCCESS`; disagreement across sources is `status_mismatch` and is owned by operations, who name the reporting source of truth per case |

### Business date, timezone, cut-off, grace window, late-arrival policy

All in `config/ruleset.baseline.yaml → reconciliation`:

- **Timezone** `Asia/Kolkata`; **cut-off** `18:00`; **grace** 120 minutes.
- **Business date** is derived from the event's own timestamp
  (`instruction_time`, `booking_time`, `value_time`), never a receipt time;
  at or after the cut-off minute it files on the next date. The rule and
  its boundary tests are in [CONTRACTS.md §3](CONTRACTS.md).
- **Late arrival.** A counterpart absent at reconciliation time is
  `pending` until cut-off plus grace on the simulated clock, then
  `unresolved` and an exception. A record that arrives *after* that is not
  rejected: it is ingested, canonicalised, and matched on the next
  `ctl reconcile`, whose candidate set is always every unresolved-or-pending
  event, not just today's — the exception it resolves is then closed by
  an operator with the match as evidence. Nothing is ever refused for
  being late; it is only ever late.
- **Business dates are absolute** in every generator config (delta D13).

### Permitted amount tolerance, and why it is safe

**Zero.** Level 1 requires paise-exact equality across originator, LMS and
bank; level 2 requires the legs to sum exactly to the instruction. There is
no tolerance parameter to widen. This is safe because the cost of the
alternative is asymmetric: a tolerance of even ₹1 turns every small
amount mismatch — precisely brief §4's `amount_mismatch` class — into a
silent match, whereas zero tolerance turns a genuine rounding difference
into an exception a person closes in seconds with the evidence attached.
Every amount is integer paise end to end (`internal/money`); there is no
floating point anywhere in the amount path to need a tolerance for.

### Rules for reversals, splits, retries, duplicates, and finality

- **Reversals.** A bank `REVERSED` leg is a canonical event in its own
  right with its own control-equation term (delta D10), never netted
  against the original. One that references an original is matched to it
  under the same window; one that references nothing is `orphan_reversal`
  after the grace window, owned by finance and engineering.
- **Splits and net settlements.** Level 2. A *referenced* split (every leg
  echoes the instruction reference) needs only its arithmetic to hold. An
  *unreferenced* split or a many-to-one net settlement is found by a
  bounded subset-sum search within `(partner, business_date)`, accepted only
  within `matching.unreferenced_corroboration_max_fan_out`, and surfaced
  as `POSSIBLE_COMPOSITE` rather than accepted when the sum holds but the
  fan-out does not. A decoy whose value equals the sum of unrelated
  instructions is never matched, because those instructions are already
  matched at L1 and are not candidates.
- **Retries.** A redelivered file (same bytes) is a transport retry:
  skipped, one audit row, no exception. A redelivered batch id with
  different bytes is a new file whose records are deduplicated at the
  business-event level. See [CONTRACTS.md §7](CONTRACTS.md).
- **Duplicates.** The same `business_event_id` submitted twice is **an
  exception** (`duplicate_business_event`), both records stored, because
  only a person can say whether it was a duplicate delivery or a duplicate
  disbursement. The original still matches; the copy never does.
- **Finality.** A `matched` event is final under its rule version: it can
  leave that state only through a new versioned event or an audited
  action, never by editing. A business date is final when a close run
  decides `close`; a `hold` names every blocking exception and its value,
  and is re-decided — reproducibly, same inputs same `close_id` — after
  the queue changes.

### Meaning of matched, pending, probable, unresolved, resolved, closed

| Term | Meaning here | Where it lives |
|---|---|---|
| **matched** | An accepted L1 or L2 group under the active rule version; the event is in `match_member` and `recon_state = matched` | `canonical_event.recon_state`, `match_group.level` |
| **pending** | No accepted match yet, and the grace window has not expired on the simulated clock; `expires_at` is set | `recon_state = pending` |
| **probable** | A level-4 score at or above `propose_threshold` and below `accept_threshold`: a `match_proposal` row that an approver must confirm before anything enters `match_member`. At or above `accept_threshold` the group is tagged `L4_PROBABLE` and never counted with L1/L2 | `match_proposal`, `match_group.level = L4_PROBABLE` |
| **unresolved** | No accepted match at any level after the grace window; a `match_trace` row per level says why; always in the exception queue | `recon_state = unresolved`, `exception` |
| **resolved** | An exception a person closed with a reason (counterpart arrived, or confirmed not material); audited | `exception.status = resolved` |
| **closed** | A business date with a `close` decision: no exception in a blocking status remained | `close_run.decision` |

`overridden` is the seventh state the queue has: a material exception an
approver distinct from the operator accepted with a reason, under
segregation of duties.

### Ownership and escalation policy for each exception class

`config/ownership.yaml`, hashed and loaded at `exceptions sync`. Per
class: owner, recommended next action, escalation path, SLA in hours, and
whether an override is permitted at all. The one non-overridable class is
`control_total_mismatch` (Finance, 12 h): a batch whose declared total
does not match cannot be attested and so cannot be closed around. See
[OPERATIONS.md §2](OPERATIONS.md) for the on-call view of the same table,
and [SCORECARDS.md](SCORECARDS.md) for a gap in how that class is raised.
