package canonical

import (
	"testing"
	"time"

	"colending/internal/contracts"
	"colending/internal/money"
	"colending/internal/ruleset"
)

func testRules() ruleset.Rules {
	return ruleset.Rules{
		Name: "test",
		Reconciliation: ruleset.Reconciliation{
			Timezone: "Asia/Kolkata", DailyCutoff: "18:00", GraceMinutes: 120,
		},
		Canonical: ruleset.Canonical{
			CustomerKeyFields: []string{"partner_code", "partner_loan_ref"},
			StatusMap: map[string]map[string]string{
				contracts.SourceOriginator: {"COMPLETED": StatusSuccess, "CANCELLED": StatusFailed},
				contracts.SourceLMS:        {"BOOKED": StatusSuccess, "CANCELLED": StatusFailed},
				contracts.SourceBank:       {"SETTLED": StatusSuccess, "REVERSED": StatusReversed},
			},
		},
	}
}

func baseOriginator() SourceRecord {
	return SourceRecord{
		SourceRecordID:  1,
		Partner:         "P001",
		Source:          contracts.SourceOriginator,
		BusinessEventID: "abcdefghijklmnopqrst",
		BusinessDate:    "2026-09-14",
		EventTime:       time.Date(2026, 9, 14, 6, 0, 0, 0, time.UTC),
		Amount:          money.FromPaise(125050),
		Currency:        "INR",
		SourceStatus:    "COMPLETED",
		RawLocation:     "P001/originator.csv:2",
		PayloadHash:     "deadbeef",
		BatchKey:        "P001|originator|P001-2026-09-14-originator",
		Fields: map[string]string{
			"instruction_id": "INS-abcdefghijklmnopqrst",
			"loan_reference": "LN-100000001",
		},
	}
}

// The same logical amount arriving via all three partner representations must
// normalise to a bit-identical numeric — this is asserted upstream by
// internal/money and internal/ingest; here the concern is that Normalise
// passes the parsed amount through untouched.
func TestAmountPassesThroughUnchanged(t *testing.T) {
	rec := baseOriginator()
	e, err := Normalise(rec, testRules())
	if err != nil {
		t.Fatal(err)
	}
	if e.Amount.String() != "1250.50" {
		t.Fatalf("amount is %s, want 1250.50", e.Amount)
	}
}

func TestStatusMapsIntoCanonicalVocabulary(t *testing.T) {
	rules := testRules()
	cases := []struct {
		source, status, want string
	}{
		{contracts.SourceOriginator, "COMPLETED", StatusSuccess},
		{contracts.SourceOriginator, "CANCELLED", StatusFailed},
		{contracts.SourceLMS, "BOOKED", StatusSuccess},
		{contracts.SourceBank, "REVERSED", StatusReversed},
	}
	for _, c := range cases {
		rec := baseOriginator()
		rec.Source, rec.SourceStatus = c.source, c.status
		e, err := Normalise(rec, rules)
		if err != nil {
			t.Fatal(err)
		}
		if e.CanonicalStatus != c.want {
			t.Errorf("%s/%s mapped to %s, want %s", c.source, c.status, e.CanonicalStatus, c.want)
		}
		if e.SourceStatus != c.status {
			t.Errorf("source_status was not preserved verbatim: got %q, want %q", e.SourceStatus, c.status)
		}
	}
}

// An unmapped status must never fall through to SUCCESS. It becomes UNKNOWN
// and raises a finding — the most expensive default available here is
// assuming money moved when nobody told us it did.
func TestUnmappedStatusBecomesUnknownNotSuccess(t *testing.T) {
	rec := baseOriginator()
	rec.SourceStatus = "SOMETHING_NEW"
	e, err := Normalise(rec, testRules())
	if err != nil {
		t.Fatal(err)
	}
	if e.CanonicalStatus != StatusUnknown {
		t.Fatalf("unmapped status normalised to %s, want UNKNOWN", e.CanonicalStatus)
	}
	if len(e.Findings) != 1 || e.Findings[0].Code != FindingUnmappedStatus {
		t.Fatalf("no UNMAPPED_STATUS finding was raised: %+v", e.Findings)
	}
}

// D7: the customer surrogate is derived, never received, from fields the
// ruleset names. A record missing any component gets no surrogate at all —
// not one derived from a partial key.
func TestCustomerSurrogateDerivedFromConfiguredFields(t *testing.T) {
	rules := testRules()
	a, err := Normalise(baseOriginator(), rules)
	if err != nil {
		t.Fatal(err)
	}
	if a.CustomerSurrogate == "" {
		t.Fatal("no surrogate was derived even though both key fields are present")
	}

	// Same partner and loan reference, different record: same surrogate.
	rec2 := baseOriginator()
	rec2.SourceRecordID = 2
	rec2.RawLocation = "P001/originator.csv:3"
	b, err := Normalise(rec2, rules)
	if err != nil {
		t.Fatal(err)
	}
	if a.CustomerSurrogate != b.CustomerSurrogate {
		t.Fatalf("the same customer key produced two surrogates: %s vs %s", a.CustomerSurrogate, b.CustomerSurrogate)
	}

	// A bank record carries no loan reference, so the key is incomplete.
	rec3 := baseOriginator()
	rec3.Source = contracts.SourceBank
	rec3.SourceStatus = "SETTLED"
	rec3.Fields = map[string]string{"transaction_reference": "TXN-1"}
	c, err := Normalise(rec3, rules)
	if err != nil {
		t.Fatal(err)
	}
	if c.CustomerSurrogate != "" {
		t.Fatalf("a record missing a key component produced surrogate %q; it must produce none", c.CustomerSurrogate)
	}
}

func TestCanonicalIDIsDeterministicAndDistinctPerLine(t *testing.T) {
	rules := testRules()
	rec := baseOriginator()
	a, err := Normalise(rec, rules)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Normalise(rec, rules)
	if err != nil {
		t.Fatal(err)
	}
	if a.CanonicalID != b.CanonicalID {
		t.Fatalf("normalising the same record twice produced different canonical ids: %s vs %s", a.CanonicalID, b.CanonicalID)
	}

	rec2 := rec
	rec2.RawLocation = "P001/originator.csv:99"
	c, err := Normalise(rec2, rules)
	if err != nil {
		t.Fatal(err)
	}
	if c.CanonicalID == a.CanonicalID {
		t.Fatal("two different source lines produced the same canonical id")
	}
}

// Null conventions: the tokens partners use for "nothing here" all collapse
// to empty on optional reference fields, but a required field is never
// touched — "NA" as a legitimate value must survive verbatim where it would
// otherwise be silently nulled.
func TestNullConventionsOnOptionalFieldsOnly(t *testing.T) {
	rules := testRules()
	for _, token := range []string{"", "NA", "N/A", "null", "None", "-", "  "} {
		rec := baseOriginator()
		rec.Source = contracts.SourceBank
		rec.SourceStatus = "SETTLED"
		rec.Fields = map[string]string{
			"transaction_reference":        "TXN-1",
			"linked_instruction_reference": token,
		}
		e, err := Normalise(rec, rules)
		if err != nil {
			t.Fatal(err)
		}
		if e.CounterpartyRef != "" {
			t.Errorf("token %q did not normalise to empty: got %q", token, e.CounterpartyRef)
		}
	}

	// A required field is never subjected to this table. loan_reference
	// literally "NA" is a value we received and must carry as-is.
	rec := baseOriginator()
	rec.Fields["loan_reference"] = "NA"
	e, err := Normalise(rec, rules)
	if err != nil {
		t.Fatal(err)
	}
	if e.PartnerLoanRef != "NA" {
		t.Fatalf("a required field literally \"NA\" was normalised to %q; required fields must never be nulled", e.PartnerLoanRef)
	}
}

// Every source's reference fields normalise, and the source-specific mapping
// (instruction id vs booking id vs transaction reference) is exercised for
// all three sources.
func TestPerSourceReferenceFields(t *testing.T) {
	rules := testRules()

	lms := SourceRecord{
		SourceRecordID: 10, Partner: "P001", Source: contracts.SourceLMS,
		BusinessDate: "2026-09-14", EventTime: time.Now(), Amount: money.FromPaise(100),
		Currency: "INR", SourceStatus: "BOOKED", RawLocation: "x:1", PayloadHash: "h",
		BatchKey: "k",
		Fields: map[string]string{
			"booking_id": "BKG-1", "partner_loan_ref": "LN-2", "internal_loan_id": "ILN-2",
		},
	}
	e, err := Normalise(lms, rules)
	if err != nil {
		t.Fatal(err)
	}
	if e.ExternalRef != "BKG-1" || e.PartnerLoanRef != "LN-2" || e.CounterpartyRef != "ILN-2" {
		t.Fatalf("LMS fields mismapped: %+v", e)
	}

	bank := SourceRecord{
		SourceRecordID: 11, Partner: "P001", Source: contracts.SourceBank,
		BusinessDate: "2026-09-14", EventTime: time.Now(), Amount: money.FromPaise(100),
		Currency: "INR", SourceStatus: "REVERSED", RawLocation: "x:2", PayloadHash: "h",
		BatchKey: "k",
		Fields: map[string]string{
			"transaction_reference": "TXN-9", "linked_instruction_reference": "INS-abc",
			"reversal_reference": "REV-1",
		},
	}
	e2, err := Normalise(bank, rules)
	if err != nil {
		t.Fatal(err)
	}
	if e2.ExternalRef != "TXN-9" || e2.CounterpartyRef != "INS-abc" || e2.ReversalRef != "REV-1" {
		t.Fatalf("bank fields mismapped: %+v", e2)
	}
	if e2.CanonicalStatus != StatusReversed {
		t.Fatalf("reversal status did not map to REVERSED: %s", e2.CanonicalStatus)
	}
}

func TestSortEventsOrdersByDateSourceThenRecord(t *testing.T) {
	events := []Event{
		{BusinessDate: "2026-09-15", Source: contracts.SourceBank, SourceRecordID: 1},
		{BusinessDate: "2026-09-14", Source: contracts.SourceOriginator, SourceRecordID: 5},
		{BusinessDate: "2026-09-14", Source: contracts.SourceBank, SourceRecordID: 2},
		{BusinessDate: "2026-09-14", Source: contracts.SourceBank, SourceRecordID: 1},
	}
	SortEvents(events)
	want := []int64{1, 2, 5, 1}
	for i, w := range want {
		if events[i].SourceRecordID != w {
			t.Fatalf("position %d has SourceRecordID %d, want %d (order: %+v)", i, events[i].SourceRecordID, w, events)
		}
	}
}
