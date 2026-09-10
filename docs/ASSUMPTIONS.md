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
