// Package contracts is the ingestion contract: which files each partner
// sends, in which representation, and which fields each source is obliged to
// carry.
//
// Brief §5 enumerates required fields per source, and the partner format
// matrix describes representation variance. Those are two different
// obligations and both are enforced here: a row missing a required field is
// quarantined with MISSING_REQUIRED_FIELD, and a row whose amount cannot be
// read in the representation this partner declared is quarantined with
// UNPARSEABLE_AMOUNT. Neither is ever discarded.
package contracts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// Source names one of the three feeds. The string values are stored on every
// source_record, so they are part of the schema, not a display label.
const (
	SourceOriginator = "originator"
	SourceLMS        = "lms"
	SourceBank       = "bank"
)

// Sources is the fixed ingestion order. Ingestion order changes nothing
// financial — every downstream read has an explicit ORDER BY — but a fixed
// order makes one run's log diffable against the previous one.
var Sources = []string{SourceOriginator, SourceLMS, SourceBank}

// AmountFormat is how a partner represents a monetary amount on the wire.
type AmountFormat string

const (
	AmountRupeeDecimal AmountFormat = "rupee_decimal"
	AmountPaiseInteger AmountFormat = "paise_integer"
	AmountFloatToken   AmountFormat = "float_token"
)

// TimeFormat is how a partner represents a timestamp on the wire.
type TimeFormat string

const (
	TimeRFC3339Offset TimeFormat = "rfc3339_offset"
	TimeEpochMillis   TimeFormat = "epoch_millis"
	TimeNaiveLocal    TimeFormat = "naive_local"
)

// Partner is one partner's complete ingestion contract.
type Partner struct {
	Code                  string       `yaml:"code"`
	Name                  string       `yaml:"name"`
	Timezone              string       `yaml:"timezone"`
	AmountFormat          AmountFormat `yaml:"amount_format"`
	TimeFormat            TimeFormat   `yaml:"time_format"`
	DeclaresControlTotals bool         `yaml:"declares_control_totals"`

	// loc is the resolved Timezone. It matters most for naive_local
	// timestamps, where the declared zone is the difference between the right
	// business date and the wrong one.
	loc *time.Location
}

// Location returns the partner's resolved timezone.
func (p Partner) Location() *time.Location { return p.loc }

// Set is the parsed contract file plus the hash of its exact bytes.
type Set struct {
	Version  int       `yaml:"version"`
	Partners []Partner `yaml:"partners"`

	// Hash is the SHA-256 of the file as read. It is recorded on every
	// ingest run, so a batch's interpretation is traceable to the exact
	// contract that produced it.
	Hash string `yaml:"-"`

	byCode map[string]Partner
}

// FileFor returns the filename a partner sends a given source's records in.
// The layout is <dir>/<partner code>/<file>, which is also the layout the
// generator writes, because a reviewer should be able to point ingestion at
// generated output with no intermediate step.
func FileFor(source string) (string, error) {
	switch source {
	case SourceOriginator:
		return "originator.csv", nil
	case SourceLMS:
		return "lms.jsonl", nil
	case SourceBank:
		return "bank.csv", nil
	default:
		return "", fmt.Errorf("contracts: unknown source %q", source)
	}
}

// ControlTotalsFile is the per-partner file declaring batch totals. A
// partner that declares no totals may still ship the file with every entry
// marked non-assertable; an absent file is equivalent.
const ControlTotalsFile = "control_totals.json"

// Load reads and validates the contract file.
func Load(path string) (Set, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Set{}, fmt.Errorf("contracts: reading %s: %w", path, err)
	}
	var s Set
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return Set{}, fmt.Errorf("contracts: parsing %s: %w", path, err)
	}
	sum := sha256.Sum256(body)
	s.Hash = hex.EncodeToString(sum[:])

	if len(s.Partners) == 0 {
		return Set{}, fmt.Errorf("contracts: %s declares no partners", path)
	}
	s.byCode = make(map[string]Partner, len(s.Partners))
	for i := range s.Partners {
		p := &s.Partners[i]
		if p.Code == "" {
			return Set{}, fmt.Errorf("contracts: partner at index %d has no code", i)
		}
		switch p.AmountFormat {
		case AmountRupeeDecimal, AmountPaiseInteger, AmountFloatToken:
		default:
			return Set{}, fmt.Errorf("contracts: partner %s: unknown amount_format %q", p.Code, p.AmountFormat)
		}
		switch p.TimeFormat {
		case TimeRFC3339Offset, TimeEpochMillis, TimeNaiveLocal:
		default:
			return Set{}, fmt.Errorf("contracts: partner %s: unknown time_format %q", p.Code, p.TimeFormat)
		}
		if p.Timezone == "" {
			return Set{}, fmt.Errorf("contracts: partner %s: timezone is required — "+
				"a naive_local timestamp with no declared zone cannot be filed on a business date", p.Code)
		}
		loc, err := time.LoadLocation(p.Timezone)
		if err != nil {
			return Set{}, fmt.Errorf("contracts: partner %s: timezone %q: %w", p.Code, p.Timezone, err)
		}
		p.loc = loc
		if _, dup := s.byCode[p.Code]; dup {
			return Set{}, fmt.Errorf("contracts: partner %s is declared twice", p.Code)
		}
		s.byCode[p.Code] = *p
	}
	return s, nil
}

// Partner looks up one partner's contract.
func (s Set) Partner(code string) (Partner, bool) {
	p, ok := s.byCode[code]
	return p, ok
}

// Codes returns every declared partner code in sorted order.
func (s Set) Codes() []string {
	out := make([]string, 0, len(s.byCode))
	for c := range s.byCode {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// Field is one field a source is contractually obliged to carry, or is
// permitted to omit.
type Field struct {
	Name string
	// Optional fields may be absent or empty. Brief §5 marks exactly two:
	// the bank's linked instruction reference ("where present") and its
	// reversal reference, which is meaningful only on a reversal. Everything
	// else absent is a contract breach.
	Optional bool
}

// requiredFields is delta D6 made executable: the brief's per-source field
// lists, as the parser enforces them.
var requiredFields = map[string][]Field{
	SourceOriginator: {
		{Name: "instruction_id"},
		{Name: "loan_reference"},
		{Name: "partner"},
		{Name: "instruction_time"},
		{Name: "received_time"},
		{Name: "amount"},
		{Name: "currency"},
		{Name: "status"},
		{Name: "batch"},
	},
	SourceLMS: {
		{Name: "booking_id"},
		{Name: "internal_loan_id"},
		{Name: "partner_loan_ref"},
		{Name: "booking_time"},
		{Name: "booked_amount"},
		{Name: "currency"},
		{Name: "status"},
		{Name: "batch"},
	},
	SourceBank: {
		{Name: "transaction_reference"},
		{Name: "linked_instruction_reference", Optional: true},
		{Name: "value_time"},
		{Name: "debit_amount"},
		{Name: "status"},
		{Name: "reversal_reference", Optional: true},
		{Name: "batch"},
	},
}

// Fields returns the declared field list for a source, in contract order.
func Fields(source string) []Field { return requiredFields[source] }

// MissingRequired returns the required fields absent or blank in fields, in
// contract order, so a quarantine reason names them deterministically.
func MissingRequired(source string, fields map[string]string) []string {
	var missing []string
	for _, f := range requiredFields[source] {
		if f.Optional {
			continue
		}
		if v, ok := fields[f.Name]; !ok || v == "" {
			missing = append(missing, f.Name)
		}
	}
	return missing
}

// AmountFieldFor names the monetary field of a source. There is one per
// source and it is not the same name in each, which is exactly the sort of
// thing worth stating once.
func AmountFieldFor(source string) string {
	switch source {
	case SourceOriginator:
		return "amount"
	case SourceLMS:
		return "booked_amount"
	case SourceBank:
		return "debit_amount"
	}
	return ""
}

// EventTimeFieldFor names the timestamp that decides which business date a
// record belongs to. It is the moment the event occurred at the partner,
// never the moment we received the file — filing on receipt time would make
// the business date depend on when somebody happened to run ingestion.
func EventTimeFieldFor(source string) string {
	switch source {
	case SourceOriginator:
		return "instruction_time"
	case SourceLMS:
		return "booking_time"
	case SourceBank:
		return "value_time"
	}
	return ""
}
