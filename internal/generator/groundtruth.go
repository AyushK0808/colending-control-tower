package generator

// GroundTruthEntry is one labelled fact about the generated population: which
// business event (or synthetic construct, for an orphan or a decoy) carries
// which anomaly, and which brief phase it belongs to. §4 and §9 both require
// Phase 1 and Phase 2 results to stay separable, so BriefPhase is carried on
// every entry rather than inferred later from the class name.
type GroundTruthEntry struct {
	AnomalyClass string   `json:"anomaly_class"`
	BriefPhase   int      `json:"brief_phase"`
	Subject      string   `json:"subject"` // business_event_id, batch id, or a synthetic id for orphans/decoys
	Partner      string   `json:"partner,omitempty"`
	BusinessDate string   `json:"business_date,omitempty"`
	Related      []string `json:"related_business_event_ids,omitempty"`
	Description  string   `json:"description"`
}

// anomaly class names. Kept as constants so ground truth, the ownership
// table (M6) and the evaluation harness (M8) never drift on spelling.
const (
	ClassMissing           = "missing"
	ClassDuplicate         = "duplicate"
	ClassAmountMismatch    = "amount_mismatch"
	ClassStatusMismatch    = "status_mismatch"
	ClassTiming            = "timing_difference"
	ClassCompositeMatch    = "composite_match"
	ClassReferenceMismatch = "reference_mismatch"
	ClassOrphanReversal    = "orphan_reversal"
	ClassSchemaDrift       = "schema_drift"
	ClassControlTotal      = "control_total_mismatch"
	ClassDecoy             = "decoy_sum_match"
)

// briefPhase maps an anomaly class to the brief §4 phase tag it was
// introduced under. D11: the tagging in the brief and in the original plan
// already agreed, so this table is just that agreement made explicit.
var briefPhase = map[string]int{
	ClassMissing:           1,
	ClassDuplicate:         1,
	ClassAmountMismatch:    1,
	ClassStatusMismatch:    1,
	ClassTiming:            1,
	ClassCompositeMatch:    1,
	ClassDecoy:             1,
	ClassReferenceMismatch: 2,
	ClassOrphanReversal:    2,
	ClassSchemaDrift:       2,
	ClassControlTotal:      2,
}
