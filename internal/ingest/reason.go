// Package ingest turns partner files into immutable source records.
//
// Three rules shape everything here.
//
// **Nothing is discarded.** A row that cannot be parsed, or that breaches its
// source's field contract, is still written to source_record — with
// ingest_status 'quarantined' and a quarantine row naming the reason. The
// evidence of what a partner actually sent survives even when we could not
// use it, because "we dropped it" is never an acceptable answer to "where did
// this rupee go".
//
// **A bad row does not poison its batch.** Quarantine is per row. The valid
// rows in the same file still land, and the batch still seals.
//
// **Idempotency has three distinct keys**, and conflating them is the classic
// failure:
//
//   - transport — sha256 of the raw file bytes. The same file delivered twice
//     produces zero new source records and an audit row. It is not an
//     exception; a retried delivery is normal.
//   - batch — (partner, source, batch id). A sealed batch is not re-ingested.
//   - business event — the same event arriving twice under different record
//     ids IS an exception. Something upstream double-submitted, and a human
//     must decide. Silently deduplicating it would hide a real double
//     disbursement.
package ingest

// Reason codes recorded on a quarantine row. They are stored, grouped and
// reported on, so they are part of the contract: add, never rename.
const (
	// ReasonMissingRequiredField — a field brief §5 requires of this source is
	// absent or blank. Delta D6.
	ReasonMissingRequiredField = "MISSING_REQUIRED_FIELD"
	// ReasonMalformedRow — the row could not be decoded at all: wrong column
	// count, unparseable JSON, unbalanced quoting.
	ReasonMalformedRow = "MALFORMED_ROW"
	// ReasonUnparseableAmount — the amount field could not be read in the
	// representation this partner's contract declares.
	ReasonUnparseableAmount = "UNPARSEABLE_AMOUNT"
	// ReasonUnparseableTimestamp — the event timestamp could not be read, so
	// the record cannot be filed on any business date.
	ReasonUnparseableTimestamp = "UNPARSEABLE_TIMESTAMP"
	// ReasonCurrencyNotSupported — a currency outside the configured set.
	ReasonCurrencyNotSupported = "CURRENCY_NOT_SUPPORTED"
	// ReasonPartnerMismatch — the row's own partner field disagrees with the
	// directory it arrived in.
	ReasonPartnerMismatch = "PARTNER_MISMATCH"
	// ReasonTruncatedFile — the file does not end at a record boundary. This
	// is the one file-level reason: a truncated file is quarantined whole,
	// because a partial final row is indistinguishable from a complete one
	// whose tail happened to be short.
	ReasonTruncatedFile = "TRUNCATED_FILE"
	// ReasonUnknownPartner — a directory whose name is in no contract.
	ReasonUnknownPartner = "UNKNOWN_PARTNER"
)

// Findings recorded against an ingested batch that are not quarantine — the
// record landed and is usable, but something about it needs a human.
const (
	// FindingDuplicateBusinessEvent — two accepted records from the same
	// source describe the same business event. Both are kept. This is the
	// half of §8 idempotency that must behave differently from a duplicate
	// file delivery.
	FindingDuplicateBusinessEvent = "DUPLICATE_BUSINESS_EVENT"
	// FindingControlTotalMismatch — the partner declared a batch count or
	// value that does not match what the file contained.
	FindingControlTotalMismatch = "CONTROL_TOTAL_MISMATCH"
	// FindingControlTotalNotAssertable — the partner declared no total for
	// this batch. Recorded explicitly so it can never be reported as
	// balanced. This is a genuine contract gap, not a passing check.
	FindingControlTotalNotAssertable = "CONTROL_TOTAL_NOT_ASSERTABLE"
)
