package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"colending/internal/contracts"
	"colending/internal/events"
)

func testContracts(t *testing.T) contracts.Set {
	t.Helper()
	set, err := contracts.Load(filepath.Join("..", "..", "config", "partners.yaml"))
	if err != nil {
		t.Fatalf("loading partner contracts: %v", err)
	}
	return set
}

func testWindow(t *testing.T) Window {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatalf("loading Asia/Kolkata: %v", err)
	}
	return Window{Loc: loc, CutoffMinute: 18 * 60}
}

// writeTree materialises a partner -> filename -> body map on disk.
func writeTree(t *testing.T, tree map[string]map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for partner, files := range tree {
		sub := filepath.Join(dir, partner)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(sub, name), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// ---------------------------------------------------------------------------
// Fixtures. Hand-written rather than generated, so the three partner format
// traps — rupee decimal, integer paise, float-looking token — are visible in
// the test source rather than buried in a seed.
// ---------------------------------------------------------------------------

// The same logical amount, ₹1,250.50, in each partner's representation.
const (
	p001Amount = "1250.50" // rupee decimal
	p002Amount = "125050"  // integer paise
	p003Amount = "1250.5"  // float-looking token
)

func p001Originator(rows ...string) string {
	return "instruction_id,loan_reference,partner,instruction_time,received_time,amount,currency,status,batch\n" +
		strings.Join(rows, "\n") + "\n"
}

func p001Row(loanRef, localTime, amount string) string {
	beID := events.BusinessEventID("P001", loanRef, "disbursement", "2026-09-14")
	return fmt.Sprintf("%s,%s,P001,%s+05:30,%s+05:30,%s,INR,COMPLETED,P001-2026-09-14-originator",
		events.InstructionRef(beID), loanRef, localTime, localTime, amount)
}

// ---------------------------------------------------------------------------

func TestAllThreeAmountRepresentationsNormaliseIdentically(t *testing.T) {
	set := testContracts(t)
	cases := map[string]string{"P001": p001Amount, "P002": p002Amount, "P003": p003Amount}

	var first int64
	for _, code := range []string{"P001", "P002", "P003"} {
		p, ok := set.Partner(code)
		if !ok {
			t.Fatalf("contract for %s is missing", code)
		}
		amount, err := ParseAmount(cases[code], p)
		if err != nil {
			t.Fatalf("%s: parsing %q: %v", code, cases[code], err)
		}
		if code == "P001" {
			first = amount.Paise()
		}
		if amount.Paise() != first {
			t.Fatalf("%s parsed %q to %d paise; P001 parsed the same logical amount to %d",
				code, cases[code], amount.Paise(), first)
		}
		if amount.String() != "1250.50" {
			t.Fatalf("%s rendered %q as %s, want 1250.50", code, cases[code], amount)
		}
	}
}

// The cut-off boundary bug is real and it moves money onto the wrong day.
// 17:59 local files on D; 18:00 and 18:01 file on D+1 — for every partner,
// whatever representation their timestamps arrive in.
func TestCutoffBoundaryAcrossAllThreeTimeFormats(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	cases := []struct {
		local string
		want  string
	}{
		{"17:59:00", "2026-09-15"},
		{"18:00:00", "2026-09-16"},
		{"18:01:00", "2026-09-16"},
	}

	for _, code := range []string{"P001", "P002", "P003"} {
		p, _ := set.Partner(code)
		for _, c := range cases {
			local, err := time.ParseInLocation("2006-01-02 15:04:05", "2026-09-15 "+c.local, p.Location())
			if err != nil {
				t.Fatal(err)
			}

			var raw string
			switch p.TimeFormat {
			case contracts.TimeRFC3339Offset:
				raw = local.Format(time.RFC3339)
			case contracts.TimeEpochMillis:
				raw = fmt.Sprintf("%d", local.UnixMilli())
			case contracts.TimeNaiveLocal:
				raw = local.Format("2006-01-02 15:04:05")
			}

			parsed, err := ParseEventTime(raw, p)
			if err != nil {
				t.Fatalf("%s: parsing %q: %v", code, raw, err)
			}
			if !parsed.Equal(local) {
				t.Fatalf("%s: %q parsed to %s, want the instant %s",
					code, raw, parsed.UTC(), local.UTC())
			}
			if got := BusinessDate(parsed, w); got != c.want {
				t.Errorf("%s: %s local (%q) filed on %s, want %s", code, c.local, raw, got, c.want)
			}
		}
	}
}

// P002 sends epoch millis, which are UTC. 18:04 IST is 12:34 UTC on the same
// calendar day — read the UTC date and you file it a day early, and every
// control total for two days is wrong.
func TestEpochMillisIsResolvedInTheBusinessZoneNotUTC(t *testing.T) {
	set := testContracts(t)
	p, _ := set.Partner("P002")
	w := testWindow(t)

	local, err := time.ParseInLocation("2006-01-02 15:04:05", "2026-09-15 18:04:00", p.Location())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseEventTime(fmt.Sprintf("%d", local.UnixMilli()), p)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.UTC().Format("2006-01-02") != "2026-09-15" {
		t.Fatalf("precondition failed: the UTC calendar date should still be the 15th, got %s", parsed.UTC())
	}
	if got := BusinessDate(parsed, w); got != "2026-09-16" {
		t.Fatalf("18:04 IST filed on %s; it is past the 18:00 cut-off and belongs to 2026-09-16", got)
	}
}

// P003 sends naive local timestamps. Parsing them as UTC shifts every record
// by five and a half hours, which is enough to move an afternoon record
// across the cut-off.
func TestNaiveLocalIsParsedInTheDeclaredZoneNotUTC(t *testing.T) {
	set := testContracts(t)
	p, _ := set.Partner("P003")
	w := testWindow(t)

	parsed, err := ParseEventTime("2026-09-15 13:00:00", p)
	if err != nil {
		t.Fatal(err)
	}
	if got := parsed.UTC().Format("15:04"); got != "07:30" {
		t.Fatalf("13:00 IST is 07:30 UTC; parsed to %s — the declared zone was ignored", got)
	}
	if got := BusinessDate(parsed, w); got != "2026-09-15" {
		t.Fatalf("13:00 local filed on %s, want 2026-09-15", got)
	}
}

func TestMalformedRowIsQuarantinedAndValidRowsInTheSameBatchStillLand(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	body := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		"this,row,has,too,few,columns",
		p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
	)
	dir := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": body}})

	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	c := plan.Counts()
	if c.Rows != 3 || c.Accepted != 2 || c.Quarantined != 1 {
		t.Fatalf("got %d rows, %d accepted, %d quarantined; want 3/2/1", c.Rows, c.Accepted, c.Quarantined)
	}

	var bad Row
	for _, row := range plan.Files[0].Rows {
		if row.Quarantined {
			bad = row
		}
	}
	if bad.ReasonCode != ReasonMalformedRow {
		t.Errorf("quarantine reason is %q, want %s", bad.ReasonCode, ReasonMalformedRow)
	}
	if bad.RawLocation != "P001/originator.csv:3" {
		t.Errorf("raw location is %q, want P001/originator.csv:3", bad.RawLocation)
	}
	// Never discarded: the evidence of what arrived is kept verbatim.
	if !strings.HasPrefix(bad.Raw, "this,row,has") {
		t.Errorf("the offending line was not preserved: %q", bad.Raw)
	}
	if len(plan.Batches) != 1 || plan.Batches[0].AcceptedCount != 2 {
		t.Fatalf("the batch did not survive its bad row: %+v", plan.Batches)
	}
}

// Delta D6: the brief's per-source field lists are a contract, and a breach
// names the field it breached rather than failing generically.
func TestMissingRequiredFieldNamesTheField(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	// An LMS booking with no internal_loan_id — a required §5 field.
	lms := `{"booking_id":"BKG-1","internal_loan_id":"","partner_loan_ref":"LN-100000001",` +
		`"booking_time":"2026-09-14T11:30:00+05:30","booked_amount":"1250.50","currency":"INR",` +
		`"status":"BOOKED","batch":"P001-2026-09-14-lms"}` + "\n"
	dir := writeTree(t, map[string]map[string]string{"P001": {"lms.jsonl": lms}})

	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	row := plan.Files[0].Rows[0]
	if !row.Quarantined || row.ReasonCode != ReasonMissingRequiredField {
		t.Fatalf("row was accepted or quarantined for the wrong reason: %+v", row)
	}
	if !strings.Contains(row.Detail, "internal_loan_id") {
		t.Errorf("quarantine detail %q does not name the missing field", row.Detail)
	}
	// The amount was still readable, so the batch's received total still
	// counts it: a control total asserts what the partner sent.
	if plan.Batches[0].ReceivedCount != 1 || plan.Batches[0].AcceptedCount != 0 {
		t.Errorf("received/accepted = %d/%d, want 1/0",
			plan.Batches[0].ReceivedCount, plan.Batches[0].AcceptedCount)
	}
}

// A truncated file is rejected whole. A partial final row is
// indistinguishable from a complete short one, and a run that ingested half
// of one and called the batch sealed would be worse than one that ingested
// none of it.
func TestTruncatedFileIsQuarantinedWholeAndPriorResultsAreIntact(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	full := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
	)
	truncated := strings.TrimSuffix(full, "\n")
	truncated = truncated[:len(truncated)-12] // cut mid-row, no trailing newline

	dir := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": truncated}})
	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Files[0].Rejected != ReasonTruncatedFile {
		t.Fatalf("file rejection is %q, want %s", plan.Files[0].Rejected, ReasonTruncatedFile)
	}
	if len(plan.Files[0].Rows) != 0 {
		t.Errorf("a truncated file contributed %d rows; it must contribute none", len(plan.Files[0].Rows))
	}
	if len(plan.Batches) != 0 {
		t.Errorf("a truncated file opened %d batches; it must open none", len(plan.Batches))
	}
	if !hasFinding(plan, ReasonTruncatedFile) {
		t.Error("no finding was recorded for the truncated file")
	}
}

// The trap named in the build plan: a partner declaring no totals must not
// silently pass the control-total check. It is recorded as not assertable,
// which is a different answer from balanced.
func TestPartnerThatDeclaresNoTotalsIsNotAssertableRatherThanBalanced(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	// P003: float token amounts, naive local timestamps, no control_totals.json.
	body := "instruction_id,loan_reference,partner,instruction_time,received_time,amount,currency,status,batch\n"
	beID := events.BusinessEventID("P003", "LN-300000001", "disbursement", "2026-09-14")
	body += fmt.Sprintf("%s,LN-300000001,P003,2026-09-14 11:00:00,2026-09-14 11:02:00,%s,INR,COMPLETED,P003-2026-09-14-originator\n",
		events.InstructionRef(beID), p003Amount)

	dir := writeTree(t, map[string]map[string]string{"P003": {"originator.csv": body}})
	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Batches) != 1 {
		t.Fatalf("want one batch, got %d", len(plan.Batches))
	}
	b := plan.Batches[0]
	if b.Assertable {
		t.Fatal("P003 declares no control totals; the batch must not be assertable")
	}
	if b.OK {
		t.Fatal("a non-assertable batch reported OK — that is the silent pass this test exists to prevent")
	}
	if !hasFinding(plan, FindingControlTotalNotAssertable) {
		t.Error("the contract gap was not recorded as a finding")
	}
	if b.AcceptedTotal.String() != "1250.50" {
		t.Errorf("P003 float token %q totalled %s, want 1250.50", p003Amount, b.AcceptedTotal)
	}
}

func TestDeclaredControlTotalMismatchIsDetected(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	body := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
	)
	// Declares two records but a total that is 99 paise short.
	declared := `{"originator":[{"batch_id":"P001-2026-09-14-originator","declared_count":2,` +
		`"declared_total_paise":250001,"control_total_assertable":true}]}`

	dir := writeTree(t, map[string]map[string]string{
		"P001": {"originator.csv": body, "control_totals.json": declared},
	})
	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	b := plan.Batches[0]
	if !b.Assertable {
		t.Fatal("the batch declares a total, so it must be assertable")
	}
	if b.OK {
		t.Fatal("a declared total 99 paise short of the file was reported as balanced")
	}
	if !hasFinding(plan, FindingControlTotalMismatch) {
		t.Error("the mismatch was not recorded as a finding")
	}

	// And the matching case still balances, so the check is not vacuous.
	declared = `{"originator":[{"batch_id":"P001-2026-09-14-originator","declared_count":2,` +
		`"declared_total_paise":250100,"control_total_assertable":true}]}`
	dir = writeTree(t, map[string]map[string]string{
		"P001": {"originator.csv": body, "control_totals.json": declared},
	})
	plan, err = BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Batches[0].OK {
		t.Fatalf("a correct declaration was reported as a mismatch: %s", controlTotalDetail(plan.Batches[0]))
	}
}

// The same business event submitted twice is an exception, not something to
// deduplicate. Both records are kept.
func TestDuplicateBusinessEventIsAFindingAndBothRecordsAreKept(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	first := p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount)
	// Same loan reference, same date, a different instruction id: the same
	// business event, submitted again.
	second := strings.Replace(first, "INS-", "INS-DUP", 1)
	body := p001Originator(first, second)

	dir := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": body}})
	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Counts().Accepted; got != 2 {
		t.Fatalf("%d records accepted, want 2 — a duplicate business event must never be silently dropped", got)
	}
	if !hasFinding(plan, FindingDuplicateBusinessEvent) {
		t.Fatal("the duplicate business event was not raised as a finding")
	}
	for _, f := range plan.Findings {
		if f.Code == FindingDuplicateBusinessEvent && len(f.RawLocations) != 2 {
			t.Errorf("the finding cites %d locations, want both", len(f.RawLocations))
		}
	}
}

// A bank row whose linked reference is stale must not be given a confident
// and wrong identity. It reaches the matcher with none at all.
func TestStaleBankReferenceYieldsNoBusinessEventID(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	beID := events.BusinessEventID("P001", "LN-100000001", "disbursement", "2026-09-14")
	header := "transaction_reference,linked_instruction_reference,value_time,debit_amount,status,reversal_reference,batch\n"
	good := fmt.Sprintf("TXN-1,%s,2026-09-14T12:30:00+05:30,%s,SETTLED,,P001-2026-09-14-bank\n",
		events.InstructionRef(beID), p001Amount)
	stale := fmt.Sprintf("TXN-2,%s-STALE,2026-09-14T12:31:00+05:30,%s,SETTLED,,P001-2026-09-14-bank\n",
		events.InstructionRef(beID), p001Amount)
	absent := fmt.Sprintf("TXN-3,,2026-09-14T12:32:00+05:30,%s,SETTLED,,P001-2026-09-14-bank\n", p001Amount)

	dir := writeTree(t, map[string]map[string]string{"P001": {"bank.csv": header + good + stale + absent}})
	plan, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	rows := plan.Files[0].Rows
	if len(rows) != 3 {
		t.Fatalf("want 3 rows, got %d", len(rows))
	}
	for i, row := range rows {
		if row.Quarantined {
			t.Fatalf("row %d was quarantined; an absent or stale optional reference is not a contract breach: %s", i, row.Detail)
		}
	}
	if rows[0].BusinessEventID != beID {
		t.Errorf("a well-formed reference did not resolve: %q", rows[0].BusinessEventID)
	}
	if rows[1].BusinessEventID != "" {
		t.Errorf("a stale reference resolved to %q; it must resolve to nothing", rows[1].BusinessEventID)
	}
	if rows[2].BusinessEventID != "" {
		t.Errorf("an absent reference resolved to %q", rows[2].BusinessEventID)
	}
}

// Planning is a pure function of the bytes on disk, the contract and the
// window. Two plans over the same directory are identical, field for field.
func TestPlanningIsDeterministic(t *testing.T) {
	set := testContracts(t)
	w := testWindow(t)

	body := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		p001Row("LN-100000002", "2026-09-14T11:05:00", p001Amount),
		p001Row("LN-100000003", "2026-09-14T11:06:00", p001Amount),
	)
	dir := writeTree(t, map[string]map[string]string{"P001": {"originator.csv": body}})

	a, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildPlan(dir, set, w)
	if err != nil {
		t.Fatal(err)
	}
	if digest(a) != digest(b) {
		t.Fatal("two plans over the same directory differ")
	}
}

// A golden digest over a fixture that exercises all three partner formats at
// once. It is committed so that a change in parsing, derivation or control
// totals has to be a deliberate decision to update this constant, rather than
// something that slips through unnoticed.
//
// Update it when the meaning of an ingested record genuinely changes. Never
// update it reflexively to make a red test green.
const goldenDigest = "b6761f5466341dda1722d2f0e458e84e790c1111fe0e56c4e14df87eafcd9f5a"

func TestGoldenPlanDigest(t *testing.T) {
	set := testContracts(t)
	plan, err := BuildPlan(goldenTree(t), set, testWindow(t))
	if err != nil {
		t.Fatal(err)
	}
	// Asserted alongside the digest so a reader can see what the fixture is
	// pinning, rather than trusting an opaque hash: three partners, three
	// formats, and the cut-off boundary landing where it should.
	byDate := map[string]int{}
	for _, f := range plan.Files {
		for _, r := range f.Rows {
			byDate[r.BusinessDate]++
		}
	}
	if byDate["2026-09-14"] != 6 || byDate["2026-09-15"] != 1 {
		t.Fatalf("fixture no longer exercises the cut-off boundary: %v", byDate)
	}
	// Three batches, not four: the partner names the batch, we derive the
	// business date. A record that crosses the cut-off stays in the batch it
	// was delivered in and is filed on the next date, which is why the
	// control equation is asserted per (source, batch) and reconciliation
	// selects on the derived date.
	if len(plan.Batches) != 3 {
		t.Fatalf("want three declared batches, one per partner, got %d", len(plan.Batches))
	}

	if got := digest(plan); got != goldenDigest {
		t.Fatalf("plan digest is %s but the committed golden is %s. "+
			"If this change is intended, update goldenDigest — and say in the commit what changed about the meaning of an ingested record.",
			got, goldenDigest)
	}
}

func goldenTree(t *testing.T) string {
	t.Helper()

	p001Body := p001Originator(
		p001Row("LN-100000001", "2026-09-14T11:00:00", p001Amount),
		p001Row("LN-100000002", "2026-09-14T17:59:00", p001Amount),
		p001Row("LN-100000003", "2026-09-14T18:00:00", p001Amount),
	)

	p002Header := "instruction_id,loan_reference,partner,instruction_time,received_time,amount,currency,status,batch\n"
	p002Body := p002Header
	for _, ref := range []string{"LN-200000001", "LN-200000002"} {
		beID := events.BusinessEventID("P002", ref, "disbursement", "2026-09-14")
		local := time.Date(2026, 9, 14, 11, 0, 0, 0, mustLoad(t))
		p002Body += fmt.Sprintf("%s,%s,P002,%d,%d,%s,INR,COMPLETED,P002-2026-09-14-originator\n",
			events.InstructionRef(beID), ref, local.UnixMilli(), local.Add(2*time.Minute).UnixMilli(), p002Amount)
	}

	p003Header := "instruction_id,loan_reference,partner,instruction_time,received_time,amount,currency,status,batch\n"
	p003Body := p003Header
	for _, ref := range []string{"LN-300000001", "LN-300000002"} {
		beID := events.BusinessEventID("P003", ref, "disbursement", "2026-09-14")
		p003Body += fmt.Sprintf("%s,%s,P003,2026-09-14 11:00:00,2026-09-14 11:02:00,%s,INR,COMPLETED,P003-2026-09-14-originator\n",
			events.InstructionRef(beID), ref, p003Amount)
	}

	return writeTree(t, map[string]map[string]string{
		"P001": {"originator.csv": p001Body},
		"P002": {"originator.csv": p002Body},
		"P003": {"originator.csv": p003Body},
	})
}

func mustLoad(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func hasFinding(p Plan, code string) bool {
	for _, f := range p.Findings {
		if f.Code == code {
			return true
		}
	}
	return false
}

// digest renders everything a plan decided, in a fixed order, and hashes it.
// Temp directory paths are deliberately excluded: they change every run and
// are not part of what the plan decided.
func digest(p Plan) string {
	var b strings.Builder
	files := append([]FilePlan(nil), p.Files...)
	sort.Slice(files, func(i, j int) bool { return files[i].RelPath < files[j].RelPath })
	for _, f := range files {
		fmt.Fprintf(&b, "file %s %s %s %d\n", f.RelPath, f.Source, f.Rejected, f.Size)
		for _, r := range f.Rows {
			fmt.Fprintf(&b, "  row %s %s %s %s %s %s %t %s %s\n",
				r.RawLocation, r.Batch, r.BusinessDate, r.BusinessEventID,
				r.Amount, r.Currency, r.Quarantined, r.ReasonCode, r.PayloadHash)
		}
	}
	for _, bp := range p.Batches {
		fmt.Fprintf(&b, "batch %s %s %s %d %s %d %s %t %t\n",
			bp.Partner, bp.Source, bp.BatchID, bp.ReceivedCount, bp.ReceivedTotal,
			bp.AcceptedCount, bp.AcceptedTotal, bp.Assertable, bp.OK)
	}
	for _, f := range p.Findings {
		fmt.Fprintf(&b, "finding %s %s %s %s\n", f.Code, f.Partner, f.Source, f.SubjectID)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
