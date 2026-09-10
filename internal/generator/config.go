package generator

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Config is the parsed form of a generator.*.yaml file.
//
// business_dates and cutoff_local are literal, never derived from the wall
// clock (delta D13): a documented seed must regenerate the same feeds and
// ground truth on any day, on any machine. A test in this package asserts
// that time.Now appears nowhere under internal/generator, which is the
// structural guarantee behind that claim.
type Config struct {
	Seed uint64 `yaml:"seed"`

	// BusinessDates are literal YYYY-MM-DD strings, anchored near submission
	// and frozen once chosen.
	BusinessDates []string `yaml:"business_dates"`
	// CutoffLocal is quoted deliberately: an unquoted 18:00 parses as the YAML
	// 1.1 sexagesimal integer 1080 in some parsers.
	CutoffLocal string `yaml:"cutoff_local"`
	Timezone    string `yaml:"timezone"`

	Partners []string `yaml:"partners"`

	Population PopulationConfig `yaml:"population"`
	Anomalies  AnomalyRates     `yaml:"anomalies"`
	Composite  CompositeConfig  `yaml:"composite"`
	Decoy      DecoyConfig      `yaml:"decoy"`
}

// PopulationConfig sizes the base set of disbursement instructions before any
// anomaly or composite shaping is applied.
type PopulationConfig struct {
	// InstructionCount is the number of distinct disbursement instructions to
	// generate, spread evenly across BusinessDates and Partners.
	InstructionCount int   `yaml:"instruction_count"`
	MinAmountPaise   int64 `yaml:"min_amount_paise"`
	MaxAmountPaise   int64 `yaml:"max_amount_paise"`
}

// AnomalyRates is the fraction of the population each Phase 1 anomaly class
// is applied to, plus fixed counts for the Phase 2 classes that are batch- or
// record-shaped rather than population-fraction-shaped.
type AnomalyRates struct {
	Missing        float64 `yaml:"missing"`
	Duplicate      float64 `yaml:"duplicate"`
	AmountMismatch float64 `yaml:"amount_mismatch"`
	StatusMismatch float64 `yaml:"status_mismatch"`
	Timing         float64 `yaml:"timing"`

	ReferenceMismatch float64 `yaml:"reference_mismatch"`
	OrphanReversal    int     `yaml:"orphan_reversal_count"`
	SchemaDrift       float64 `yaml:"schema_drift"`
	ControlTotal      int     `yaml:"control_total_mismatch_count"`
}

// CompositeConfig sizes the three composite shapes: referenced split,
// unreferenced split, and many-to-one net settlement.
type CompositeConfig struct {
	ReferencedSplitCount   int `yaml:"referenced_split_count"`
	UnreferencedSplitCount int `yaml:"unreferenced_split_count"`
	NetSettlementCount     int `yaml:"net_settlement_count"`
	MinLegs                int `yaml:"min_legs"`
	MaxLegs                int `yaml:"max_legs"`
}

// DecoyConfig sizes the sum-match decoys: unrelated instructions, same
// partner and value date, whose amounts happen to sum to an unrelated bank
// debit. They must never be matched, and the exit gate asserts decoy_count >
// 0 so a seed can never make the headline false-match metric vacuous.
type DecoyConfig struct {
	Count        int `yaml:"count"`
	LegsPerDecoy int `yaml:"legs_per_decoy"`
}

// Load reads and validates a generator config file.
func Load(path string) (Config, error) {
	c, _, err := LoadWithHash(path)
	return c, err
}

// LoadWithHash is Load plus the SHA-256 of the raw file bytes, recorded in
// manifest.json so a reviewer can tell which literal config file produced a
// given run.
func LoadWithHash(path string) (Config, string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Config{}, "", fmt.Errorf("generator: reading %s: %w", path, err)
	}
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return Config{}, "", fmt.Errorf("generator: parsing %s: %w", path, err)
	}
	sum := sha256.Sum256(body)
	return c, hex.EncodeToString(sum[:]), c.Validate()
}

func (c Config) Validate() error {
	if len(c.BusinessDates) < 3 {
		return fmt.Errorf("generator: at least 3 business_dates are required, got %d", len(c.BusinessDates))
	}
	if len(c.Partners) < 3 {
		return fmt.Errorf("generator: at least 3 partners are required, got %d", len(c.Partners))
	}
	if c.CutoffLocal == "" {
		return fmt.Errorf("generator: cutoff_local is required")
	}
	if c.Timezone == "" {
		return fmt.Errorf("generator: timezone is required")
	}
	if c.Population.InstructionCount < 1000 {
		return fmt.Errorf("generator: population.instruction_count must be >= 1000, got %d", c.Population.InstructionCount)
	}
	if c.Population.MinAmountPaise <= 0 || c.Population.MaxAmountPaise <= c.Population.MinAmountPaise {
		return fmt.Errorf("generator: population amount range is invalid")
	}
	if c.Decoy.Count <= 0 {
		return fmt.Errorf("generator: decoy.count must be > 0 — a seed with no decoys makes the false-match metric vacuous")
	}
	if c.Decoy.LegsPerDecoy < 2 {
		return fmt.Errorf("generator: decoy.legs_per_decoy must be >= 2")
	}
	if c.Composite.MinLegs < 2 || c.Composite.MaxLegs < c.Composite.MinLegs {
		return fmt.Errorf("generator: composite leg range is invalid")
	}
	return nil
}
