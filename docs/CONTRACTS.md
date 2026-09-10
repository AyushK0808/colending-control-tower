# Ingestion contracts

What each partner sends, what we are entitled to expect of it, and what
happens when it does not arrive that way.

The machine-readable half of this document is
[`config/partners.yaml`](../config/partners.yaml). It is hashed and the hash is
recorded on every ingest run, because reading `125050` as rupees rather than
paise is a hundred-fold error in a control total — a format description is not
a rule of ours, but it can still change a rupee, so it is versioned like one.

---

## 1. Required fields, per source

Brief §5 enumerates these. A row missing any non-optional field is quarantined
with `MISSING_REQUIRED_FIELD`, naming the field.

| Source | Required | Optional |
|---|---|---|
| Originator | `instruction_id`, `loan_reference`, `partner`, `instruction_time`, `received_time`, `amount`, `currency`, `status`, `batch` | — |
| LMS | `booking_id`, `internal_loan_id`, `partner_loan_ref`, `booking_time`, `booked_amount`, `currency`, `status`, `batch` | — |
| Bank / settlement | `transaction_reference`, `value_time`, `debit_amount`, `status`, `batch` | `linked_instruction_reference`, `reversal_reference` |

Exactly two fields are optional, and both are optional for a reason the brief
states: the bank carries a linked instruction reference *"where present"*, and
a reversal reference is meaningful only on a reversal. Everything else absent
is a contract breach.

## 2. Format matrix

| Partner | Amount | Timestamp | Declares control totals |
|---|---|---|---|
| P001 | `rupee_decimal` — `"1250.50"` | `rfc3339_offset` — `"…T11:30:00+05:30"` | yes |
| P002 | `paise_integer` — `"125050"` | `epoch_millis` — UTC instant | yes |
| P003 | `float_token` — `"1250.5"` | `naive_local` — no offset, IST implied | **no** |

Each column is a distinct way to lose money.

- **`paise_integer` read as rupees** is a 100× error. This is why the format is
  declared in a hashed file rather than inferred from the token.
- **`float_token` parsed through `float64`** yields `125000.00000000001` and
  drifts control totals by paise. Nothing in the amount path uses `float64`;
  `internal/money` parses the token as a decimal string into integer paise, and
  its tests demonstrate the drift that would otherwise occur.
- **`epoch_millis` read in UTC** files an 18:04 IST record on the previous
  business date. The instant is converted into the business zone before the
  date is read off it.
- **`naive_local` parsed as UTC** shifts every record by 5½ hours, which is
  enough to move an afternoon record across the cut-off. It is parsed in the
  partner's declared zone, which is why `timezone` is a required field of the
  contract.

## 3. Business date

```
local  = event_time in the ruleset's reconciliation.timezone
date   = local's calendar date
if local time-of-day >= reconciliation.daily_cutoff:  date = date + 1 day
```

The boundary is inclusive at the cut-off minute, so a record belongs to exactly
one date and none can land in both. `17:59` files on D; `18:00` and `18:01`
file on D+1. Tested for all three timestamp representations.

The timestamp used is the one the *event* carries — `instruction_time`,
`booking_time`, `value_time` — never a receipt time. Filing on receipt would
make the business date depend on when somebody happened to run ingestion.

Note that a **batch may span business dates**. The partner names the batch; we
derive the date. A record delivered in `P001-2026-09-14-originator` that
crosses the cut-off is filed on the 15th and stays in that batch, which is why
the control equation is asserted per `(source_system, batch_id)` while
reconciliation selects on the derived date.

## 4. Control totals

Two counts are kept per batch and they answer different questions:

- **received** — every row whose amount was readable, accepted or not. A row we
  rejected was still sent, so this is what a declared total is checked against.
- **accepted** — what reconciliation will actually see.

Reporting only one of them would either turn every schema breach into a
spurious control-total failure, or hide rows that never landed.

### The P003 contract gap

P003 declares no control totals at all. This is recorded as
`control_total_assertable = false` with a `NULL` verdict, and surfaced as a
`CONTROL_TOTAL_NOT_ASSERTABLE` finding. A database constraint
(`source_batch_assertable_has_verdict`) makes the alternative impossible: a
batch with no declared total *may not* carry a verdict.

This is a genuine limitation of what we can assert about P003's feeds, not a
passing check. Nine of the twenty-seven batches in seed A cannot be balanced
against anything, and the reports say so.

## 5. Quarantine reason codes

Nothing is ever discarded. A rejected row is still written to `source_record`
with `ingest_status = 'quarantined'`, and a `quarantine` row names why. "We
dropped it" is never an acceptable answer to "where did this rupee go".

| Code | Meaning |
|---|---|
| `MISSING_REQUIRED_FIELD` | A §5-required field is absent or blank. |
| `MALFORMED_ROW` | Wrong column count, unparseable JSON, unbalanced quoting. |
| `UNPARSEABLE_AMOUNT` | The amount could not be read in the declared representation. |
| `UNPARSEABLE_TIMESTAMP` | No business date can be derived. |
| `CURRENCY_NOT_SUPPORTED` | Outside the configured scope. Never converted — there is no rate here. |
| `PARTNER_MISMATCH` | The row's own partner field disagrees with the directory it arrived in. |
| `TRUNCATED_FILE` | File-level. The file does not end at a record boundary. |

A truncated file is rejected **whole**: a partial final row is
indistinguishable from a complete short one, and no batch it would have
contributed to is sealed. Its bytes are deliberately not claimed as ingested,
so a corrected redelivery works.

## 6. Findings

Distinct from quarantine: these records **landed and are usable**, but
something about them needs a person. The M6 exception queue is fed from here.

| Code | Meaning |
|---|---|
| `DUPLICATE_BUSINESS_EVENT` | The same business event was submitted twice. Both records are kept. |
| `CONTROL_TOTAL_MISMATCH` | The declared count or value does not match what arrived. |
| `CONTROL_TOTAL_NOT_ASSERTABLE` | The partner declared nothing to check against. |

The duplicate check deliberately excludes the bank feed. Several bank records
for one business event is a legitimate shape — a settlement paid in legs — and
telling a split apart from a double payment requires reconciling the amounts
against the instruction. That is the composite matcher's job, not ingestion's.
Flagging every split here would bury the real double submissions under them.

## 7. Three kinds of idempotency, three keys

Conflating these is the classic failure, and one branch of it is an automatic
gate failure. They are keyed differently on purpose:

| Level | Key | Behaviour |
|---|---|---|
| Transport | `sha256(raw file bytes)` | Skipped. Zero new records, one audit row. **Not** an exception — a redelivered file is a retry. |
| Batch | `(partner, source, batch_id)` | Sealed once. Reconciliation refuses to run on an unsealed batch. |
| Business event | `business_event_id` | **An exception.** Something upstream submitted twice, and the difference between a duplicate delivery and a duplicate disbursement is exactly what an operator must be shown rather than have decided for them. |

Re-ingesting an unchanged directory changes nothing: no new records, no new
findings, no new audit rows beyond one per skipped delivery. There is a test
that asserts each of those counts individually.

## 8. Transport

`REDIS_ENABLED=false` (the default) uses an in-process queue;
`REDIS_ENABLED=true` uses a Redis Stream with a consumer group and a single
draining consumer. The same code path runs over both.

The transport moves *work items* — "this file is ready to be read" — never
financial decisions. Every read that decides an outcome carries its own
`ORDER BY` over stored fields. That is why one consumer is sufficient, and why
swapping the transport cannot change a rupee.

A message is acknowledged only after its transaction commits, so a run that
fails part way resumes rather than silently consuming work it did not do.
