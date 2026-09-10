package generator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
)

// Version identifies the generator's own logic, independent of the config
// file's hash. A quality-report.json from an old binary run against a new
// config is visibly distinguishable from one run entirely on the old code.
const Version = "0.2.0"

// Manifest is the small, stable summary of one generation run: enough to
// know, without reading any data, whether two runs are the same run.
type Manifest struct {
	Seed              uint64 `json:"seed"`
	GeneratorVersion  string `json:"generator_version"`
	ConfigHash        string `json:"config_hash"`
	InstructionCount  int    `json:"instruction_count"`
	SourceRecordCount int    `json:"source_record_count"`
}

// QualityReport is the human-facing summary committed alongside a seed's
// data: row counts, anomaly counts, and totals broken down by partner.
type QualityReport struct {
	Seed                 uint64            `json:"seed"`
	GeneratorVersion     string            `json:"generator_version"`
	RowCountsBySource    map[string]int    `json:"row_counts_by_source"`
	UniqueBusinessEvents int               `json:"unique_business_events"`
	AnomalyCounts        map[string]int    `json:"anomaly_counts_by_class"`
	SourceTotalsINR      map[string]string `json:"source_totals_inr_by_source"`
	PerPartner           []PartnerSummary  `json:"per_partner"`
}

// PartnerSummary is one partner's slice of the quality report.
type PartnerSummary struct {
	Partner        string `json:"partner"`
	OriginatorRows int    `json:"originator_rows"`
	LMSRows        int    `json:"lms_rows"`
	BankRows       int    `json:"bank_rows"`
}

// BuildManifest summarises one run for manifest.json.
func BuildManifest(cfg Config, configHash string, res Result) Manifest {
	total := 0
	for _, recs := range res.Originator {
		total += len(recs)
	}
	for _, recs := range res.LMS {
		total += len(recs)
	}
	for _, recs := range res.Bank {
		total += len(recs)
	}
	return Manifest{
		Seed:              cfg.Seed,
		GeneratorVersion:  Version,
		ConfigHash:        configHash,
		InstructionCount:  len(res.Population),
		SourceRecordCount: total,
	}
}

// BuildQualityReport summarises one run for quality-report.json.
func BuildQualityReport(cfg Config, res Result) QualityReport {
	rowCounts := map[string]int{"originator": 0, "lms": 0, "bank": 0}
	totalsPaise := map[string]int64{"originator": 0, "lms": 0, "bank": 0}
	uniqueEvents := map[string]bool{}

	var partners []PartnerSummary
	for i, p := range res.Partners {
		style := quirkFor(i).Amount
		o := res.Originator[p]
		l := res.LMS[p]
		b := res.Bank[p]
		rowCounts["originator"] += len(o)
		rowCounts["lms"] += len(l)
		rowCounts["bank"] += len(b)
		for _, r := range o {
			totalsPaise["originator"] += parseAmountPaise(r.Amount, style)
		}
		for _, r := range l {
			totalsPaise["lms"] += parseAmountPaise(r.BookedAmount, style)
		}
		for _, r := range b {
			totalsPaise["bank"] += parseAmountPaise(r.DebitAmount, style)
		}
		partners = append(partners, PartnerSummary{Partner: p, OriginatorRows: len(o), LMSRows: len(l), BankRows: len(b)})
	}
	for _, inst := range res.Population {
		uniqueEvents[inst.BusinessEventID] = true
	}

	anomalyCounts := map[string]int{}
	for _, g := range res.GroundTruth {
		anomalyCounts[g.AnomalyClass]++
	}

	totalsINR := map[string]string{}
	for source, paise := range totalsPaise {
		totalsINR[source] = formatAmount(paise, AmountRupeeDecimal)
	}

	sort.Slice(partners, func(i, j int) bool { return partners[i].Partner < partners[j].Partner })

	return QualityReport{
		Seed:                 cfg.Seed,
		GeneratorVersion:     Version,
		RowCountsBySource:    rowCounts,
		UniqueBusinessEvents: len(uniqueEvents),
		AnomalyCounts:        anomalyCounts,
		SourceTotalsINR:      totalsINR,
		PerPartner:           partners,
	}
}

// WriteJSON writes v to path as indented JSON.
func WriteJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
