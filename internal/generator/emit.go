package generator

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// WriteFiles serialises res to dataDir: one originator.csv, lms.jsonl and
// bank.csv per partner, plus a control-totals.json per partner where the
// partner's quirk actually declares totals.
func WriteFiles(res Result, dataDir string) error {
	for _, partner := range res.Partners {
		dir := filepath.Join(dataDir, partner)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("generator: creating %s: %w", dir, err)
		}

		if err := writeOriginatorCSV(filepath.Join(dir, "originator.csv"), res.Originator[partner]); err != nil {
			return err
		}
		if err := writeLMSJSONL(filepath.Join(dir, "lms.jsonl"), res.LMS[partner]); err != nil {
			return err
		}
		if err := writeBankCSV(filepath.Join(dir, "bank.csv"), res.Bank[partner]); err != nil {
			return err
		}
		if err := writeControlTotals(filepath.Join(dir, "control_totals.json"), res.ControlTotals[partner]); err != nil {
			return err
		}
	}
	return nil
}

func writeOriginatorCSV(path string, recs []OriginatorRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()

	header := []string{"instruction_id", "loan_reference", "partner", "instruction_time", "received_time", "amount", "currency", "status", "batch"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range recs {
		row := []string{r.InstructionID, r.LoanReference, r.Partner, r.InstructionTime, r.ReceivedTime, r.Amount, r.Currency, r.Status, r.Batch}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeBankCSV(path string, recs []BankRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()

	header := []string{"transaction_reference", "linked_instruction_reference", "value_time", "debit_amount", "status", "reversal_reference", "batch"}
	if err := w.Write(header); err != nil {
		return err
	}
	for _, r := range recs {
		row := []string{r.TransactionRef, r.LinkedInstructionRef, r.ValueTime, r.DebitAmount, r.Status, r.ReversalRef, r.Batch}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeLMSJSONL(path string, recs []LMSRecord) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range recs {
		if err := enc.Encode(struct {
			BookingID      string `json:"booking_id"`
			InternalLoanID string `json:"internal_loan_id"`
			PartnerLoanRef string `json:"partner_loan_ref"`
			BookingTime    string `json:"booking_time"`
			BookedAmount   string `json:"booked_amount"`
			Currency       string `json:"currency"`
			Status         string `json:"status"`
			Batch          string `json:"batch"`
		}{r.BookingID, r.InternalLoanID, r.PartnerLoanRef, r.BookingTime, r.BookedAmount, r.Currency, r.Status, r.Batch}); err != nil {
			return err
		}
	}
	return nil
}

func writeControlTotals(path string, bySource map[string][]ControlTotalEntry) error {
	// Sources with nothing assertable at all still get an entry (all
	// non-assertable), so the ingester can tell "no trailer" from "no file".
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(bySource)
}

// WriteGroundTruth writes ground-truth.jsonl to truthDir. Ground truth lives
// in its own directory so it can be gitignored and kept out of anything the
// system under test can read at runtime.
func WriteGroundTruth(entries []GroundTruthEntry, truthDir string) error {
	if err := os.MkdirAll(truthDir, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(truthDir, "ground-truth.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range entries {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return nil
}

// Emit is the whole generator run as one call: load and hash the config,
// generate, clear and write the feeds directory and the ground-truth
// directory, and write the manifest and quality report. cmd/gen and
// `ctl demo` both call it, so the demo generates exactly what the
// documented command generates.
//
// Ground truth must never share a directory with the feeds: the control
// binary is pointed at dataDir, and nothing but `ctl evaluate` may see
// truthDir.
func Emit(configPath, dataDir, truthDir string) (Manifest, error) {
	if dataDir == truthDir {
		return Manifest{}, fmt.Errorf("generator: --out and --truth must be different directories")
	}
	cfg, configHash, err := LoadWithHash(configPath)
	if err != nil {
		return Manifest{}, err
	}
	res, err := Generate(cfg)
	if err != nil {
		return Manifest{}, err
	}
	if err := os.RemoveAll(dataDir); err != nil {
		return Manifest{}, fmt.Errorf("generator: clearing %s: %w", dataDir, err)
	}
	if err := os.RemoveAll(truthDir); err != nil {
		return Manifest{}, fmt.Errorf("generator: clearing %s: %w", truthDir, err)
	}
	if err := WriteFiles(res, dataDir); err != nil {
		return Manifest{}, err
	}
	if err := WriteGroundTruth(res.GroundTruth, truthDir); err != nil {
		return Manifest{}, err
	}
	manifest := BuildManifest(cfg, configHash, res)
	if err := WriteJSON(filepath.Join(truthDir, "manifest.json"), manifest); err != nil {
		return Manifest{}, err
	}
	if err := WriteJSON(filepath.Join(dataDir, "quality-report.json"), BuildQualityReport(cfg, res)); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}
