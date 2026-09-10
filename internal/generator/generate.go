package generator

import (
	"fmt"
	"sort"
	"time"

	"colending/internal/events"
)

// Result is everything one generation run produces, ready to be written to
// disk by cmd/gen.
type Result struct {
	Originator    map[string][]OriginatorRecord // by partner
	LMS           map[string][]LMSRecord
	Bank          map[string][]BankRecord
	ControlTotals map[string]map[string][]ControlTotalEntry // partner -> source -> entries
	GroundTruth   []GroundTruthEntry
	Population    []Instruction
	Partners      []string
	BusinessDates []string
}

// ControlTotalEntry is one batch's declared control total, as the partner
// asserted it. Declared_count is nil, and Assertable false, for a partner
// whose feed never states a total — that is a contract gap to be recorded
// honestly, not a balance to be silently assumed as zero.
type ControlTotalEntry struct {
	BatchID            string `json:"batch_id"`
	DeclaredCount      *int   `json:"declared_count"`
	DeclaredTotalPaise *int64 `json:"declared_total_paise"`
	Assertable         bool   `json:"control_total_assertable"`
}

// Generate runs the full deterministic pipeline: population, composite
// shaping, anomaly injection, decoys, and ground truth — in that fixed
// order, every time, for a given config.
func Generate(cfg Config) (Result, error) {
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return Result{}, fmt.Errorf("generator: loading timezone %q: %w", cfg.Timezone, err)
	}
	streams := NewStreams(cfg.Seed)

	population, err := GeneratePopulation(cfg, streams)
	if err != nil {
		return Result{}, err
	}

	quirks := make(map[string]Quirk, len(cfg.Partners))
	for i, p := range cfg.Partners {
		quirks[p] = quirkFor(i)
	}

	res := Result{
		Originator:    map[string][]OriginatorRecord{},
		LMS:           map[string][]LMSRecord{},
		Bank:          map[string][]BankRecord{},
		ControlTotals: map[string]map[string][]ControlTotalEntry{},
		Population:    population,
		Partners:      cfg.Partners,
		BusinessDates: cfg.BusinessDates,
	}
	for _, p := range cfg.Partners {
		res.ControlTotals[p] = map[string][]ControlTotalEntry{}
	}

	used := make(map[int]bool, len(population))

	// 1. Composite shapes, selected first so record-level anomalies below never
	// land on an instruction that composite generation has already claimed.
	if err := applyComposites(cfg, streams, population, quirks, loc, used, &res); err != nil {
		return Result{}, err
	}

	// 2. Decoys. Independent of `used`: the member instructions keep their own
	// normal, unperturbed bank leg — the decoy is a wholly additional record.
	applyDecoys(cfg, streams, population, quirks, loc, &res)

	// 3. Phase 1 record-level anomalies, in fixed order, one class per
	// instruction, then Phase 2 record-level anomalies over what remains.
	classOrder := []string{
		ClassMissing, ClassDuplicate, ClassAmountMismatch, ClassStatusMismatch, ClassTiming,
		ClassReferenceMismatch, ClassSchemaDrift,
	}
	rates := map[string]float64{
		ClassMissing:           cfg.Anomalies.Missing,
		ClassDuplicate:         cfg.Anomalies.Duplicate,
		ClassAmountMismatch:    cfg.Anomalies.AmountMismatch,
		ClassStatusMismatch:    cfg.Anomalies.StatusMismatch,
		ClassTiming:            cfg.Anomalies.Timing,
		ClassReferenceMismatch: cfg.Anomalies.ReferenceMismatch,
		ClassSchemaDrift:       cfg.Anomalies.SchemaDrift,
	}

	for _, class := range classOrder {
		rate := rates[class]
		for i, inst := range population {
			if used[i] {
				continue
			}
			if streams.Anomaly.Float64() >= rate {
				continue
			}
			used[i] = true
			applyRecordAnomaly(class, inst, quirks[inst.Partner], loc, &res)
		}
	}

	// 4. The remaining, unclaimed population: the happy path.
	for i, inst := range population {
		if used[i] {
			continue
		}
		emitClean(inst, quirks[inst.Partner], loc, &res)
	}

	// 5. Fixed-count Phase 2 classes that are not population-fraction shaped.
	if err := applyOrphanReversals(cfg, streams, loc, &res); err != nil {
		return Result{}, err
	}

	finalizeControlTotals(cfg, quirks, &res)
	applyControlTotalMismatches(cfg, streams, &res)

	sortResult(&res)
	return res, nil
}

func emitClean(inst Instruction, quirk Quirk, loc *time.Location, res *Result) {
	appendHappyPath(inst, quirk, loc, res)
}

// appendHappyPath writes one originator, one LMS and one bank record for
// inst, fully consistent with one another.
func appendHappyPath(inst Instruction, quirk Quirk, loc *time.Location, res *Result) {
	o, l, b, _ := buildTriple(inst, quirk, loc)
	res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
	res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
	res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)
}

// buildTriple builds the three consistent, unperturbed source records for
// inst. Anomaly injectors call this and then mutate the result rather than
// duplicating the field-mapping logic.
func buildTriple(inst Instruction, quirk Quirk, loc *time.Location) (OriginatorRecord, LMSRecord, BankRecord, error) {
	ids := deterministicIDs(inst)
	o, err := buildOriginator(inst, quirk, loc, ids.instructionID)
	if err != nil {
		return OriginatorRecord{}, LMSRecord{}, BankRecord{}, err
	}
	l, err := buildLMS(inst, quirk, loc, ids.internalLoanID, ids.bookingID)
	if err != nil {
		return OriginatorRecord{}, LMSRecord{}, BankRecord{}, err
	}
	b, err := buildBank(inst, quirk, loc, ids.transactionRef, ids.instructionID, inst.AmountPaise)
	if err != nil {
		return OriginatorRecord{}, LMSRecord{}, BankRecord{}, err
	}
	return o, l, b, nil
}

type recordIDs struct {
	instructionID  string
	internalLoanID string
	bookingID      string
	transactionRef string
}

// deterministicIDs derives every record ID for an instruction from its
// business_event_id rather than from a random stream, so IDs are stable
// across runs without needing their own stream and without ever colliding
// between instructions.
func deterministicIDs(inst Instruction) recordIDs {
	base := inst.BusinessEventID
	return recordIDs{
		instructionID:  events.InstructionRef(base),
		internalLoanID: "ILN-" + base,
		bookingID:      "BKG-" + base,
		transactionRef: "TXN-" + base,
	}
}

func sortResult(res *Result) {
	// Map iteration order is random in Go; every emitted slice must be sorted
	// before serialisation or the same seed would produce byte-different files
	// between runs.
	for p := range res.Originator {
		sort.Slice(res.Originator[p], func(i, j int) bool {
			return res.Originator[p][i].InstructionID < res.Originator[p][j].InstructionID
		})
	}
	for p := range res.LMS {
		sort.Slice(res.LMS[p], func(i, j int) bool {
			return res.LMS[p][i].BookingID < res.LMS[p][j].BookingID
		})
	}
	for p := range res.Bank {
		sort.Slice(res.Bank[p], func(i, j int) bool {
			return res.Bank[p][i].TransactionRef < res.Bank[p][j].TransactionRef
		})
	}
	sort.Slice(res.GroundTruth, func(i, j int) bool {
		a, b := res.GroundTruth[i], res.GroundTruth[j]
		if a.AnomalyClass != b.AnomalyClass {
			return a.AnomalyClass < b.AnomalyClass
		}
		return a.Subject < b.Subject
	})
}

func groundTruth(class, subject, partner, businessDate, description string, related []string) GroundTruthEntry {
	return GroundTruthEntry{
		AnomalyClass: class,
		BriefPhase:   briefPhase[class],
		Subject:      subject,
		Partner:      partner,
		BusinessDate: businessDate,
		Related:      related,
		Description:  description,
	}
}
