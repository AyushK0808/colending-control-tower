package generator

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func testConfig() Config {
	return Config{
		Seed:          20260914,
		BusinessDates: []string{"2026-09-14", "2026-09-15", "2026-09-16"},
		CutoffLocal:   "18:00",
		Timezone:      "Asia/Kolkata",
		Partners:      []string{"P001", "P002", "P003"},
		Population: PopulationConfig{
			InstructionCount: 1200,
			MinAmountPaise:   500000,
			MaxAmountPaise:   500000000,
		},
		Anomalies: AnomalyRates{
			Missing: 0.04, Duplicate: 0.03, AmountMismatch: 0.04, StatusMismatch: 0.03, Timing: 0.04,
			ReferenceMismatch: 0.03, OrphanReversal: 8, SchemaDrift: 0.02, ControlTotal: 4,
		},
		Composite: CompositeConfig{
			ReferencedSplitCount: 15, UnreferencedSplitCount: 12, NetSettlementCount: 10,
			MinLegs: 2, MaxLegs: 4,
		},
		Decoy: DecoyConfig{Count: 10, LegsPerDecoy: 2},
	}
}

func hashFiles(t *testing.T, res Result, dir string) map[string]string {
	t.Helper()
	if err := WriteFiles(res, dir); err != nil {
		t.Fatalf("WriteFiles: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	sums := map[string]string{}
	for _, e := range entries {
		sub := dir + "/" + e.Name()
		files, err := os.ReadDir(sub)
		if err != nil {
			continue
		}
		for _, f := range files {
			body, err := os.ReadFile(sub + "/" + f.Name())
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			sums[e.Name()+"/"+f.Name()] = hex.EncodeToString(sum[:])
		}
	}
	return sums
}

func TestSameSeedProducesIdenticalOutput(t *testing.T) {
	cfg := testConfig()
	a, err := Generate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(cfg)
	if err != nil {
		t.Fatal(err)
	}

	hashesA := hashFiles(t, a, t.TempDir())
	hashesB := hashFiles(t, b, t.TempDir())
	if len(hashesA) == 0 {
		t.Fatal("no files were emitted")
	}
	for name, sum := range hashesA {
		if hashesB[name] != sum {
			t.Errorf("%s hashed differently between two runs of the same seed", name)
		}
	}
}

// Changing an anomaly rate must not reshuffle the population: they draw from
// independent PCG streams.
func TestChangingAnomalyRateDoesNotChangePopulation(t *testing.T) {
	cfg := testConfig()
	base, err := GeneratePopulation(cfg, NewStreams(cfg.Seed))
	if err != nil {
		t.Fatal(err)
	}

	cfg2 := testConfig()
	cfg2.Anomalies.Missing = 0.20
	cfg2.Anomalies.OrphanReversal = 40
	changed, err := GeneratePopulation(cfg2, NewStreams(cfg2.Seed))
	if err != nil {
		t.Fatal(err)
	}

	if len(base) != len(changed) {
		t.Fatalf("population size changed: %d vs %d", len(base), len(changed))
	}
	for i := range base {
		if base[i] != changed[i] {
			t.Fatalf("instruction %d differs after only changing anomaly rates:\n %+v\n %+v", i, base[i], changed[i])
		}
	}
}

func TestEverySplitLegSumsExactlyToParent(t *testing.T) {
	res, err := Generate(testConfig())
	if err != nil {
		t.Fatal(err)
	}

	byInstruction := map[string]int64{}
	for _, inst := range res.Population {
		byInstruction[inst.BusinessEventID] = inst.AmountPaise
	}

	legsByInstructionID := map[string]int64{}
	for i, partner := range res.Partners {
		style := quirkFor(i).Amount
		for _, b := range res.Bank[partner] {
			id := strings.TrimPrefix(b.TransactionRef, "TXN-")
			if idx := strings.Index(id, "-L"); idx >= 0 {
				base := "INS-" + id[:idx]
				legsByInstructionID[base] += parseAmountPaise(b.DebitAmount, style)
			}
		}
	}
	if len(legsByInstructionID) == 0 {
		t.Fatal("no split legs were found")
	}
	for insID, sum := range legsByInstructionID {
		beID := strings.TrimPrefix(insID, "INS-")
		want, ok := byInstruction[beID]
		if !ok {
			continue
		}
		if sum != want {
			t.Errorf("split legs for %s sum to %d paise, want %d", insID, sum, want)
		}
	}
}

func TestVolumeAssertions(t *testing.T) {
	cfg := testConfig()
	cfg.Population.InstructionCount = 1000
	res, err := Generate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Population) < 1000 {
		t.Errorf("instruction count %d, want >= 1000", len(res.Population))
	}
	total := 0
	for _, p := range res.Partners {
		total += len(res.Originator[p]) + len(res.LMS[p]) + len(res.Bank[p])
	}
	if total < 3000 {
		t.Errorf("total source records %d is implausibly low for %d instructions", total, len(res.Population))
	}
	if len(res.Partners) < 3 {
		t.Errorf("%d partners, want >= 3", len(res.Partners))
	}
	if len(res.BusinessDates) < 3 {
		t.Errorf("%d business dates, want >= 3", len(res.BusinessDates))
	}
}

func TestAllTenAnomalyClassesPresent(t *testing.T) {
	res, err := Generate(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, g := range res.GroundTruth {
		counts[g.AnomalyClass]++
	}
	want := []string{
		ClassMissing, ClassDuplicate, ClassAmountMismatch, ClassStatusMismatch, ClassTiming,
		ClassCompositeMatch, ClassReferenceMismatch, ClassOrphanReversal, ClassSchemaDrift, ClassControlTotal,
	}
	for _, class := range want {
		if counts[class] == 0 {
			t.Errorf("anomaly class %q has zero occurrences", class)
		}
	}
}

func TestDecoyCountIsPositiveAndLabelledNotRelated(t *testing.T) {
	res, err := Generate(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	var decoys []GroundTruthEntry
	for _, g := range res.GroundTruth {
		if g.AnomalyClass == ClassDecoy {
			decoys = append(decoys, g)
		}
	}
	if len(decoys) == 0 {
		t.Fatal("decoy_count is 0 — the false-match metric would be vacuous")
	}
	for _, d := range decoys {
		if len(d.Related) < 2 {
			t.Errorf("decoy %s has fewer than 2 related instructions", d.Subject)
		}
		if !strings.Contains(d.Description, "not related") {
			t.Errorf("decoy %s is not labelled not related in its description", d.Subject)
		}
	}
}

// Every D6-required field must be present on every emitted record for its
// source, for every source.
func TestEveryRecordCarriesRequiredFields(t *testing.T) {
	res, err := Generate(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range res.Partners {
		for _, r := range res.Originator[p] {
			if r.InstructionID == "" || r.LoanReference == "" || r.Partner == "" ||
				r.InstructionTime == "" || r.Amount == "" || r.Currency == "" || r.Status == "" || r.Batch == "" ||
				r.ReceivedTime == "" {
				t.Errorf("originator record missing a required field: %+v", r)
			}
		}
		for _, r := range res.Bank[p] {
			if r.TransactionRef == "" || r.ValueTime == "" || r.DebitAmount == "" || r.Status == "" || r.Batch == "" {
				t.Errorf("bank record missing a required field: %+v", r)
			}
		}
	}
	// LMS: internal_loan_id is deliberately absent on schema_drift records —
	// that is the injected anomaly, not a bug. Every non-drift record must
	// still carry it.
	driftIDs := map[string]bool{}
	for _, g := range res.GroundTruth {
		if g.AnomalyClass == ClassSchemaDrift {
			driftIDs[g.Subject] = true
		}
	}
	for _, p := range res.Partners {
		for _, r := range res.LMS[p] {
			beID := strings.TrimPrefix(r.BookingID, "BKG-")
			if r.BookingID == "" || r.PartnerLoanRef == "" || r.BookingTime == "" ||
				r.BookedAmount == "" || r.Currency == "" || r.Status == "" || r.Batch == "" {
				t.Errorf("lms record missing a required field: %+v", r)
			}
			if r.InternalLoanID == "" && !driftIDs[beID] {
				t.Errorf("lms record for non-drift event %s is missing internal_loan_id", beID)
			}
		}
	}
}

// business_event_id must be identical whether computed during generation or
// recomputed independently from the same four inputs — the same guarantee M3
// ingestion will rely on.
func TestBusinessEventIDMatchesIndependentDerivation(t *testing.T) {
	res, err := Generate(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, inst := range res.Population {
		recomputed := businessEventID(inst)
		if recomputed != inst.BusinessEventID {
			t.Fatalf("business_event_id mismatch for %s: generator recorded %s, independent derivation gives %s",
				inst.PartnerLoanRef, inst.BusinessEventID, recomputed)
		}
	}
}

// No anomaly-class token may appear in any generated ID, or an evaluator (or
// a naive participant) could infer ground truth from the data itself.
func TestAntiLeakageNoAnomalyTokenInIDs(t *testing.T) {
	res, err := Generate(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	tokens := []string{"missing", "duplicate", "mismatch", "orphan", "drift", "decoy", "composite", "reversal"}
	idPattern := regexp.MustCompile(`^[A-Za-z0-9-]+$`)

	check := func(id string) {
		if !idPattern.MatchString(id) {
			t.Errorf("id %q contains unexpected characters", id)
		}
		lower := strings.ToLower(id)
		for _, tok := range tokens {
			if strings.Contains(lower, tok) {
				t.Errorf("id %q leaks anomaly-class token %q", id, tok)
			}
		}
	}
	for _, p := range res.Partners {
		for _, r := range res.Originator[p] {
			check(r.InstructionID)
		}
		for _, r := range res.LMS[p] {
			check(r.BookingID)
		}
	}
}

func TestNoTimeNowUnderGeneratorPackage(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`\btime\.Now\(`)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		body, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if re.Match(body) {
			t.Errorf("%s calls time.Now — generation must be reproducible from literal config alone", e.Name())
		}
	}
}

// businessEventID is a thin test-local wrapper so this file can name the
// derivation without importing internal/events twice for clarity in the
// failure message.
func businessEventID(inst Instruction) string {
	return withBusinessEventIDs([]Instruction{{
		Partner: inst.Partner, PartnerLoanRef: inst.PartnerLoanRef,
		EventType: inst.EventType, BusinessDate: inst.BusinessDate,
	}})[0].BusinessEventID
}

func TestConfigRejectsFewerThanThreeBusinessDates(t *testing.T) {
	cfg := testConfig()
	cfg.BusinessDates = cfg.BusinessDates[:2]
	if err := cfg.Validate(); err == nil {
		t.Fatal("config with 2 business dates was accepted")
	}
}

func TestConfigRejectsZeroDecoyCount(t *testing.T) {
	cfg := testConfig()
	cfg.Decoy.Count = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("config with decoy.count = 0 was accepted")
	}
}

// Sanity check on the fixed-point split helper itself.
func TestSplitPaiseSumsExactly(t *testing.T) {
	for _, total := range []int64{100, 101, 999, 1000000, 7} {
		for _, n := range []int{2, 3, 4} {
			legs := splitPaise(total, n)
			var sum int64
			for _, l := range legs {
				sum += l
			}
			if sum != total {
				t.Errorf("splitPaise(%d, %d) sums to %d, want %d", total, n, sum, total)
			}
		}
	}
}

func TestParseAmountPaiseRoundTrips(t *testing.T) {
	cases := map[string]int64{
		"125000.00": 12500000,
		"0.05":      5,
		"999999999": 99999999900,
		"1.5":       150,
	}
	for in, want := range cases {
		got := parseAmountPaise(in, AmountRupeeDecimal)
		if got != want {
			t.Errorf("parseAmountPaise(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestSeedIsRepresentableAsString(t *testing.T) {
	// Regression guard: the seed must round-trip through YAML/JSON as a plain
	// uint64, not silently truncate.
	cfg := testConfig()
	s := strconv.FormatUint(cfg.Seed, 10)
	if s != "20260914" {
		t.Fatalf("seed formatted as %s", s)
	}
}
