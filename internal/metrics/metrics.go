// Package metrics implements brief §9's performance measure and D9: wall
// time per stage, rows processed, rows/sec, runtime.MemStats high-water
// mark, dataset size, Go version, OS/arch, and CPU count — for every stage
// command (ingest, canonicalize, reconcile, exception sync, close).
//
// A Report is written to two places: the run_metrics table, so it can be
// queried and joined against a run's audit trail, and reports/run-metrics.json,
// appended to rather than overwritten, so a reviewer can watch performance
// across a sequence of commands without a database connection.
//
// rows_per_sec is the one deliberate exception to this codebase's "no
// float64 in the amount path" rule (internal/money): it is a throughput
// figure, never a rupee, and reporting it honestly requires a real division.
package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultReportPath is where reports/run-metrics.json lives, relative to the
// repository root — the same convention config/*.yaml files use.
const DefaultReportPath = "reports/run-metrics.json"

// Stage is one phase of wall time within a command.
type Stage struct {
	Name          string    `json:"name"`
	StartedAt     time.Time `json:"started_at"`
	FinishedAt    time.Time `json:"finished_at"`
	WallMS        int64     `json:"wall_ms"`
	RowsProcessed int       `json:"rows_processed"`
}

// Report is one command invocation's complete performance record.
type Report struct {
	RunID        string `json:"run_id"`
	Kind         string `json:"kind"`
	RuleVersion  string `json:"rule_version,omitempty"`
	BusinessDate string `json:"business_date,omitempty"`

	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	WallMS     int64     `json:"wall_ms"`

	DatasetSize   int     `json:"dataset_size"`
	RowsProcessed int     `json:"rows_processed"`
	RowsPerSec    float64 `json:"rows_per_sec"`

	MemHighWaterBytes uint64 `json:"mem_high_water_bytes"`
	GoVersion         string `json:"go_version"`
	OS                string `json:"os"`
	Arch              string `json:"arch"`
	CPUCount          int    `json:"cpu_count"`

	Stages []Stage `json:"stages"`

	GeneratedAt time.Time `json:"generated_at"`
}

// NewReport starts a report. Call AddStage as each phase completes, then
// Finish once, with the peak memory SampleMemory observed.
func NewReport(runID, kind, ruleVersion, businessDate string, started time.Time) *Report {
	return &Report{
		RunID: runID, Kind: kind, RuleVersion: ruleVersion, BusinessDate: businessDate,
		StartedAt: started,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		CPUCount:  runtime.NumCPU(),
	}
}

// AddStage records one completed phase.
func (r *Report) AddStage(name string, started, finished time.Time, rows int) {
	r.Stages = append(r.Stages, Stage{
		Name: name, StartedAt: started, FinishedAt: finished,
		WallMS: finished.Sub(started).Milliseconds(), RowsProcessed: rows,
	})
}

// Finish totals the report: wall time, dataset size, rows/sec and the peak
// memory a MemorySampler observed across the run.
func (r *Report) Finish(finished time.Time, datasetSize int, memHighWater uint64) {
	r.FinishedAt = finished
	r.WallMS = finished.Sub(r.StartedAt).Milliseconds()
	r.DatasetSize = datasetSize
	r.MemHighWaterBytes = memHighWater
	r.GeneratedAt = finished

	rows := 0
	for _, s := range r.Stages {
		rows += s.RowsProcessed
	}
	r.RowsProcessed = rows
	if r.WallMS > 0 {
		r.RowsPerSec = float64(rows) / (float64(r.WallMS) / 1000.0)
	}
}

// MemorySampler tracks the highest HeapAlloc runtime.MemStats reported while
// it is running — a genuine high-water mark, not a single end-of-run
// snapshot, which would systematically understate peak usage on anything
// that frees memory before the command returns.
type MemorySampler struct {
	mu   sync.Mutex
	max  uint64
	stop chan struct{}
	done chan struct{}
}

// StartMemorySampler begins sampling immediately and every interval
// thereafter, until Stop is called.
func StartMemorySampler(interval time.Duration) *MemorySampler {
	s := &MemorySampler{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		s.sample()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	return s
}

func (s *MemorySampler) sample() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	s.mu.Lock()
	if ms.HeapAlloc > s.max {
		s.max = ms.HeapAlloc
	}
	s.mu.Unlock()
}

// Stop halts sampling and returns the highest HeapAlloc value observed.
func (s *MemorySampler) Stop() uint64 {
	close(s.stop)
	<-s.done
	s.sample() // one last reading so a very short run is not reported as zero
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.max
}

// AppendJSON appends r to the JSON array at path, creating the file and its
// parent directory if neither exists yet. Appending rather than overwriting
// is what lets reports/run-metrics.json accumulate one entry per command
// invocation across a session.
func AppendJSON(path string, r Report) error {
	var reports []Report
	if body, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(body, &reports); err != nil {
			return fmt.Errorf("metrics: %s exists but is not a JSON array of reports: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("metrics: reading %s: %w", path, err)
	}

	reports = append(reports, r)

	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("metrics: creating %s: %w", dir, err)
		}
	}
	body, err := json.MarshalIndent(reports, "", "  ")
	if err != nil {
		return fmt.Errorf("metrics: marshalling %s: %w", path, err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return fmt.Errorf("metrics: writing %s: %w", path, err)
	}
	return nil
}

// Persist writes the report to the run_metrics table.
func Persist(ctx context.Context, pool *pgxpool.Pool, r Report) error {
	stages, err := json.Marshal(r.Stages)
	if err != nil {
		return fmt.Errorf("metrics: marshalling stages: %w", err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO run_metrics
			(run_id, kind, started_at, finished_at, wall_ms, dataset_size, rows_processed, rows_per_sec,
			 mem_high_water_bytes, go_version, os, arch, cpu_count, business_date, rule_version, stages, recorded_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14,'')::date,NULLIF($15,''),$16,$17)`,
		r.RunID, r.Kind, r.StartedAt, r.FinishedAt, r.WallMS, r.DatasetSize, r.RowsProcessed, r.RowsPerSec,
		int64(r.MemHighWaterBytes), r.GoVersion, r.OS, r.Arch, r.CPUCount, r.BusinessDate, r.RuleVersion, stages, r.GeneratedAt)
	if err != nil {
		return fmt.Errorf("metrics: writing run_metrics for %s: %w", r.RunID, err)
	}
	return nil
}
