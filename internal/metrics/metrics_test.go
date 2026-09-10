package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReportCarriesEveryRequiredField is M7's §9 performance-measure exit
// gate: reports/run-metrics.json must contain wall time per stage, rows
// processed, rows/sec, a MemStats high-water mark, dataset size, Go version,
// OS/arch, and CPU count.
func TestReportCarriesEveryRequiredField(t *testing.T) {
	started := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	r := NewReport("run-test-1", "reconcile", "deadbeef", "2026-09-17", started)

	stage1Start := started
	stage1End := started.Add(2 * time.Second)
	r.AddStage("fetch", stage1Start, stage1End, 100)

	stage2Start := stage1End
	stage2End := stage2Start.Add(3 * time.Second)
	r.AddStage("persist", stage2Start, stage2End, 100)

	r.Finish(stage2End, 100, 12345678)

	if r.RunID == "" {
		t.Error("run_id is empty")
	}
	if len(r.Stages) != 2 {
		t.Fatalf("%d stages, want 2", len(r.Stages))
	}
	for _, s := range r.Stages {
		if s.WallMS <= 0 {
			t.Errorf("stage %s: wall_ms = %d, want > 0", s.Name, s.WallMS)
		}
	}
	if r.WallMS != 5000 {
		t.Errorf("total wall_ms = %d, want 5000", r.WallMS)
	}
	if r.RowsProcessed != 200 {
		t.Errorf("rows_processed = %d, want 200 (sum across stages)", r.RowsProcessed)
	}
	if r.RowsPerSec <= 0 {
		t.Error("rows_per_sec is not positive")
	}
	if r.MemHighWaterBytes == 0 {
		t.Error("mem_high_water_bytes is zero")
	}
	if r.GoVersion == "" {
		t.Error("go_version is empty")
	}
	if r.OS == "" {
		t.Error("os is empty")
	}
	if r.Arch == "" {
		t.Error("arch is empty")
	}
	if r.CPUCount <= 0 {
		t.Error("cpu_count is not positive")
	}
	if r.DatasetSize != 100 {
		t.Errorf("dataset_size = %d, want 100", r.DatasetSize)
	}

	// Round-trip through JSON: the file format is the contract, not just the
	// in-memory struct.
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"run_id", "kind", "started_at", "finished_at", "wall_ms",
		"dataset_size", "rows_processed", "rows_per_sec",
		"mem_high_water_bytes", "go_version", "os", "arch", "cpu_count", "stages",
	} {
		if _, ok := m[field]; !ok {
			t.Errorf("JSON report is missing required field %q", field)
		}
	}
}

func TestAppendJSONAccumulatesAcrossCalls(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run-metrics.json")

	started := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	r1 := NewReport("run-1", "ingest", "abc", "", started)
	r1.Finish(started.Add(time.Second), 10, 1000)
	if err := AppendJSON(path, *r1); err != nil {
		t.Fatal(err)
	}

	r2 := NewReport("run-2", "canonicalize", "abc", "", started)
	r2.Finish(started.Add(time.Second), 20, 2000)
	if err := AppendJSON(path, *r2); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var reports []Report
	if err := json.Unmarshal(body, &reports); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 {
		t.Fatalf("%d reports in the file, want 2 (one per AppendJSON call)", len(reports))
	}
	if reports[0].RunID != "run-1" || reports[1].RunID != "run-2" {
		t.Errorf("reports = %+v", reports)
	}
}

func TestMemorySamplerObservesAPositiveHighWaterMark(t *testing.T) {
	s := StartMemorySampler(5 * time.Millisecond)
	// Allocate to give the sampler something real to see.
	buf := make([][]byte, 0, 1000)
	for i := 0; i < 1000; i++ {
		buf = append(buf, make([]byte, 1024))
	}
	time.Sleep(20 * time.Millisecond)
	peak := s.Stop()
	if peak == 0 {
		t.Fatal("memory sampler reported a zero high-water mark")
	}
	_ = buf
}
