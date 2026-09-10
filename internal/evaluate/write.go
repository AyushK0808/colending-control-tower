package evaluate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Write emits the full evaluation bundle to outDir: scorecard.json,
// confusion-matrix.json, false-matches.jsonl, unresolved.jsonl and
// failed-cases.jsonl.
func Write(res Result, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("evaluate: creating %s: %w", outDir, err)
	}
	if err := writeJSON(filepath.Join(outDir, "scorecard.json"), res.Scorecard); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(outDir, "confusion-matrix.json"), res.ConfusionMatrix); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(outDir, "false-matches.jsonl"), res.FalseMatches); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(outDir, "unresolved.jsonl"), res.Unresolved); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(outDir, "failed-cases.jsonl"), res.FailedCases); err != nil {
		return err
	}
	return nil
}

func writeJSON(path string, v any) error {
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("evaluate: marshalling %s: %w", path, err)
	}
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		return fmt.Errorf("evaluate: writing %s: %w", path, err)
	}
	return nil
}

func writeJSONL[T any](path string, rows []T) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("evaluate: creating %s: %w", path, err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return fmt.Errorf("evaluate: writing %s: %w", path, err)
		}
	}
	return nil
}
