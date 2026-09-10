// Package canonical turns an accepted source record into the one shape the
// rest of the system reasons about.
//
// Three source systems, three amount representations, three timestamp
// representations and three status vocabularies arrive here; one canonical
// event leaves. Everything downstream — matching, the control equation, the
// exception queue, the close decision — reads canonical events and never a
// source record, so a partner-specific quirk cannot leak past this boundary.
//
// # What is preserved
//
// Normalisation is additive, never destructive. `source_status` is kept
// verbatim beside the canonical status, `raw_location` names the file and line
// the record came from, and `payload_hash` commits to the exact field values
// that were normalised. From any canonical row you can retrieve the untouched
// source line; there is a test that does exactly that.
//
// # What is never guessed
//
// An unrecognised source status becomes UNKNOWN and raises a finding. It does
// not fall through to SUCCESS. Assuming that a status nobody told us about
// means the money moved is the most expensive default available here, and the
// only honest alternative to guessing is saying so.
package canonical

import (
	"crypto/sha256"
	"encoding/base32"
	"fmt"
	"sort"
	"strings"
	"time"

	"colending/internal/contracts"
	"colending/internal/money"
	"colending/internal/ruleset"
)

// Canonical status values. The brief names four; UNKNOWN is the fifth and it
// exists so that "we were not told how to read this" is representable. A
// vocabulary with no way to say "I do not know" forces a guess.
const (
	StatusSuccess  = "SUCCESS"
	StatusPending  = "PENDING"
	StatusFailed   = "FAILED"
	StatusReversed = "REVERSED"
	StatusUnknown  = "UNKNOWN"
)

// FindingUnmappedStatus is raised when a source status has no entry in the
// active ruleset's status map.
const FindingUnmappedStatus = "UNMAPPED_STATUS"

// SourceRecord is the input to normalisation: an accepted row as it was
// stored, plus the field map the parser produced from it.
type SourceRecord struct {
	SourceRecordID  int64
	Partner         string
	Source          string
	BusinessEventID string
	BusinessDate    string
	EventTime       time.Time
	Amount          money.Amount
	Currency        string
	SourceStatus    string
	RawLocation     string
	PayloadHash     string
	BatchKey        string
	Fields          map[string]string
}

// Event is the canonical form. One per accepted source record: the control
// equation in M5 is a partition of exactly this set, which is why the identity
// is per record rather than per business event.
type Event struct {
	CanonicalID     string
	SourceRecordID  int64
	BusinessEventID string // empty where the record carries no verifiable identity

	Partner      string
	Source       string
	EventType    string
	BusinessDate string
	EventTime    time.Time

	Amount   money.Amount
	Currency string

	// SourceStatus is kept verbatim. CanonicalStatus is the mapped value, and
	// the two are stored side by side so a disputed mapping can be re-decided
	// without going back to the file.
	SourceStatus    string
	CanonicalStatus string

	// ExternalRef is the identifier the source calls its own record by.
	// CounterpartyRef is the identifier it uses for the other side, where it
	// has one. ReversalRef is set only on a reversal.
	ExternalRef     string
	CounterpartyRef string
	ReversalRef     string

	// PartnerLoanRef is the partner's own reference for the loan, where the
	// source carries one. The bank does not.
	PartnerLoanRef string

	// CustomerSurrogate is derived, never received. Empty where any component
	// of the configured key is missing.
	CustomerSurrogate string

	RawLocation string
	PayloadHash string
	BatchKey    string

	// Findings are things worth a person's attention that do not stop the
	// record being canonicalised.
	Findings []Finding
}

// Finding is a non-blocking observation raised during normalisation.
type Finding struct {
	Code      string
	SubjectID string
	Detail    string
}

// eventTypeDisbursement is the only event type in this scope.
const eventTypeDisbursement = "disbursement"

// nullTokens are the strings partners use to mean "nothing here".
//
// They are applied to optional reference fields only, and deliberately not to
// required ones. A required field that literally contains "NA" is a value the
// partner sent and we are obliged to carry it: nulling it would silently
// rewrite an identifier, and the record would then fail to match for a reason
// no one could trace back to a decision we made. If "NA" is not a usable
// reference, matching will say so with evidence, which is the honest outcome.
var nullTokens = map[string]bool{
	"":     true,
	"-":    true,
	"na":   true,
	"n/a":  true,
	"nil":  true,
	"none": true,
	"null": true,
}

// optionalRef normalises an optional reference field: the tokens partners use
// for "nothing here" all collapse to the empty string, which is stored as SQL
// NULL.
func optionalRef(raw string) string {
	if nullTokens[strings.ToLower(strings.TrimSpace(raw))] {
		return ""
	}
	return strings.TrimSpace(raw)
}

// Normalise turns one accepted source record into a canonical event under the
// given rules.
//
// It is a pure function of the record and the rules — no clock, no database,
// no randomness — so the same record under the same rule version always
// produces a bit-identical canonical row. That is what lets M5 recompute the
// whole state from zero in a scratch schema and compare hashes.
func Normalise(rec SourceRecord, rules ruleset.Rules) (Event, error) {
	e := Event{
		SourceRecordID:  rec.SourceRecordID,
		BusinessEventID: rec.BusinessEventID,
		Partner:         rec.Partner,
		Source:          rec.Source,
		EventType:       eventTypeDisbursement,
		BusinessDate:    rec.BusinessDate,
		EventTime:       rec.EventTime.UTC(),
		Amount:          rec.Amount,
		Currency:        strings.ToUpper(strings.TrimSpace(rec.Currency)),
		SourceStatus:    rec.SourceStatus,
		RawLocation:     rec.RawLocation,
		PayloadHash:     rec.PayloadHash,
		BatchKey:        rec.BatchKey,
	}

	switch rec.Source {
	case contracts.SourceOriginator:
		e.ExternalRef = rec.Fields["instruction_id"]
		e.PartnerLoanRef = rec.Fields["loan_reference"]
		e.CounterpartyRef = rec.Fields["loan_reference"]
	case contracts.SourceLMS:
		e.ExternalRef = rec.Fields["booking_id"]
		e.PartnerLoanRef = rec.Fields["partner_loan_ref"]
		e.CounterpartyRef = optionalRef(rec.Fields["internal_loan_id"])
	case contracts.SourceBank:
		e.ExternalRef = rec.Fields["transaction_reference"]
		e.CounterpartyRef = optionalRef(rec.Fields["linked_instruction_reference"])
		e.ReversalRef = optionalRef(rec.Fields["reversal_reference"])
	default:
		return Event{}, fmt.Errorf("canonical: unknown source system %q", rec.Source)
	}

	e.CanonicalStatus = mapStatus(rec.Source, rec.SourceStatus, rules)
	if e.CanonicalStatus == StatusUnknown {
		e.Findings = append(e.Findings, Finding{
			Code:      FindingUnmappedStatus,
			SubjectID: rec.RawLocation,
			Detail: fmt.Sprintf("%s status %q has no entry in the active ruleset's status_map; "+
				"recorded as UNKNOWN rather than assumed to have succeeded", rec.Source, rec.SourceStatus),
		})
	}

	e.CustomerSurrogate = customerSurrogate(e, rules.Canonical.CustomerKeyFields)
	e.CanonicalID = canonicalID(e)
	return e, nil
}

// mapStatus reads the source's vocabulary through the active ruleset.
// Comparison is case-insensitive on the source value because casing is a
// presentation detail no partner contract pins, but the mapping itself is
// exact: a status that is not listed is UNKNOWN, never a nearest match.
func mapStatus(source, sourceStatus string, rules ruleset.Rules) string {
	table, ok := rules.Canonical.StatusMap[source]
	if !ok {
		return StatusUnknown
	}
	want := strings.ToUpper(strings.TrimSpace(sourceStatus))
	for from, to := range table {
		if strings.ToUpper(strings.TrimSpace(from)) == want {
			return to
		}
	}
	return StatusUnknown
}

// canonicalFieldValue resolves one of the names permitted in
// canonical.customer_key_fields.
//
// The set is closed on purpose. Allowing arbitrary raw field names would let a
// ruleset edit reach into a partner's wire format, and the whole point of the
// canonical layer is that nothing downstream depends on that.
func canonicalFieldValue(e Event, name string) (string, bool) {
	switch name {
	case "partner_code":
		return e.Partner, true
	case "partner_loan_ref":
		return e.PartnerLoanRef, true
	case "business_event_id":
		return e.BusinessEventID, true
	case "counterparty_ref":
		return e.CounterpartyRef, true
	case "currency":
		return e.Currency, true
	default:
		return "", false
	}
}

// customerSurrogate derives the surrogate from the configured fields.
//
// Delta D7: brief §5 requires a customer surrogate in the canonical model and
// no source contract requires anyone to supply one. Deriving it keeps the
// column meaningful without inventing an identity, and keeping the inputs in
// the ruleset means the assumption is versioned rather than buried.
//
// A record missing any component yields no surrogate at all. Hashing a partial
// key would give every bank record with no loan reference the same surrogate,
// silently merging unrelated customers into one — which is worse than an empty
// column by a wide margin.
func customerSurrogate(e Event, fields []string) string {
	parts := make([]string, 0, len(fields))
	for _, name := range fields {
		v, known := canonicalFieldValue(e, name)
		if !known || v == "" {
			return ""
		}
		parts = append(parts, v)
	}
	if len(parts) == 0 {
		return ""
	}
	return hash20(strings.Join(parts, "|"))
}

// canonicalID is derived rather than allocated, so re-deriving the whole
// canonical table from source records produces the same identifiers. M5's
// `verify full` rebuilds state from zero in a scratch schema and compares it
// to the live one; a sequence-allocated id would make that comparison
// impossible.
//
// It commits to the source system, the lineage location and the payload hash:
// two records from different lines cannot collide, and the same line
// re-canonicalised is the same event.
func canonicalID(e Event) string {
	return hash20(strings.Join([]string{e.Partner, e.Source, e.RawLocation, e.PayloadHash}, "|"))
}

func hash20(s string) string {
	sum := sha256.Sum256([]byte(s))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return strings.ToLower(enc[:20])
}

// SortEvents orders events the way every deterministic read of them must:
// business date, then source system, then the source record they came from.
// Ordering never comes from insertion order, a map, or a goroutine schedule.
func SortEvents(events []Event) {
	sort.Slice(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if a.BusinessDate != b.BusinessDate {
			return a.BusinessDate < b.BusinessDate
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.SourceRecordID < b.SourceRecordID
	})
}
