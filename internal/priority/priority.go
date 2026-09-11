// Package priority is brief §7's prioritisation model (M13): a transparent,
// configurable ranking over exactly the six factors the brief names —
// value, age, customer impact, close dependency, recurrence, regulatory
// relevance — with a per-factor contribution breakdown for every row, so
// two adjacent rows can always be explained relative to each other.
//
// It is a pure package. It reads a config file and scores inputs; it holds
// no database handle and writes nothing. Priority is the order people work
// in, not what the numbers are: nothing here can change an amount, a
// state, or a close decision, and the queue is re-ranked on every read from
// whatever the config file says right now — which is what makes "change a
// weight, the queue reorders, no code change" true rather than aspirational.
package priority

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"time"

	"gopkg.in/yaml.v3"

	"colending/internal/money"
)

// DefaultPath is where the priority model lives, relative to the repository
// root — the same convention every other config file uses.
const DefaultPath = "config/priority.yaml"

// Factors is the closed, ordered set of factor names. Closed so a config
// file cannot invent a seventh; ordered so every breakdown displays the
// same way.
var Factors = []string{"value", "age", "customer_impact", "close_dependency", "recurrence", "regulatory_relevance"}

// Config is the parsed, hashed model.
type Config struct {
	Name string
	Hash string

	Weights map[string]float64

	ValueCap        money.Amount
	AgeCapHours     float64
	SLABreachFloor  float64
	RecurrenceCap   float64
	CloseNonOverrid float64
	CloseOverrid    float64
	CloseReleased   float64

	CustomerImpact      map[string]float64
	RegulatoryRelevance map[string]float64
}

type configFile struct {
	Name    string             `yaml:"name"`
	Weights map[string]float64 `yaml:"weights"`
	Scales  struct {
		ValueCapINR                   string  `yaml:"value_cap_inr"`
		AgeCapHours                   float64 `yaml:"age_cap_hours"`
		SLABreachFloor                float64 `yaml:"sla_breach_floor"`
		RecurrenceCap                 float64 `yaml:"recurrence_cap"`
		CloseDependencyNonOverridable float64 `yaml:"close_dependency_non_overridable"`
		CloseDependencyOverridable    float64 `yaml:"close_dependency_overridable"`
		CloseDependencyReleased       float64 `yaml:"close_dependency_released"`
	} `yaml:"scales"`
	CustomerImpact      map[string]float64 `yaml:"customer_impact"`
	RegulatoryRelevance map[string]float64 `yaml:"regulatory_relevance"`
}

// Load reads and validates the model file, and hashes its bytes.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("priority: reading %s: %w", path, err)
	}
	return Parse(raw)
}

// Parse decodes a model from bytes. Exposed so tests can vary one weight
// without touching the committed file.
func Parse(raw []byte) (Config, error) {
	var f configFile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return Config{}, fmt.Errorf("priority: parsing: %w", err)
	}
	sum := sha256.Sum256(raw)

	c := Config{
		Name:                f.Name,
		Hash:                hex.EncodeToString(sum[:]),
		Weights:             f.Weights,
		AgeCapHours:         f.Scales.AgeCapHours,
		SLABreachFloor:      f.Scales.SLABreachFloor,
		RecurrenceCap:       f.Scales.RecurrenceCap,
		CloseNonOverrid:     f.Scales.CloseDependencyNonOverridable,
		CloseOverrid:        f.Scales.CloseDependencyOverridable,
		CloseReleased:       f.Scales.CloseDependencyReleased,
		CustomerImpact:      f.CustomerImpact,
		RegulatoryRelevance: f.RegulatoryRelevance,
	}
	if c.Name == "" {
		return Config{}, fmt.Errorf("priority: name is required")
	}
	for _, name := range Factors {
		w, ok := c.Weights[name]
		if !ok {
			return Config{}, fmt.Errorf("priority: weights.%s is required — every one of brief §7's six factors must be weighted, even at 0", name)
		}
		if w < 0 {
			return Config{}, fmt.Errorf("priority: weights.%s must not be negative (%v)", name, w)
		}
	}
	for name := range c.Weights {
		if !isFactor(name) {
			return Config{}, fmt.Errorf("priority: weights.%s is not one of the six factors: %v", name, Factors)
		}
	}
	cap, err := money.ParseDecimal(f.Scales.ValueCapINR)
	if err != nil || cap.Cmp(money.Zero) <= 0 {
		return Config{}, fmt.Errorf("priority: scales.value_cap_inr must be a positive amount, got %q", f.Scales.ValueCapINR)
	}
	c.ValueCap = cap
	if c.AgeCapHours <= 0 || c.RecurrenceCap <= 0 {
		return Config{}, fmt.Errorf("priority: scales.age_cap_hours and scales.recurrence_cap must be positive")
	}
	for name, v := range map[string]float64{
		"sla_breach_floor": c.SLABreachFloor, "close_dependency_non_overridable": c.CloseNonOverrid,
		"close_dependency_overridable": c.CloseOverrid, "close_dependency_released": c.CloseReleased,
	} {
		if v < 0 || v > 1 {
			return Config{}, fmt.Errorf("priority: scales.%s must be in [0,1], got %v", name, v)
		}
	}
	for table, m := range map[string]map[string]float64{"customer_impact": c.CustomerImpact, "regulatory_relevance": c.RegulatoryRelevance} {
		if len(m) == 0 {
			return Config{}, fmt.Errorf("priority: %s table is required", table)
		}
		for class, v := range m {
			if v < 0 || v > 1 {
				return Config{}, fmt.Errorf("priority: %s.%s must be in [0,1], got %v", table, class, v)
			}
		}
	}
	return c, nil
}

func isFactor(name string) bool {
	for _, f := range Factors {
		if f == name {
			return true
		}
	}
	return false
}

// MaxScore is the score an exception would get with every factor at 1 —
// the denominator for the normalised share the UI displays.
func (c Config) MaxScore() float64 {
	total := 0.0
	for _, name := range Factors {
		total += c.Weights[name]
	}
	return total
}

// Inputs is what the model needs to know about one exception. Every field
// is a fact the exception record already carries or a count the caller
// derives from the queue; nothing is inferred here.
type Inputs struct {
	ExceptionID    string
	Classification string
	Amount         money.Amount
	DetectedAt     time.Time
	SLADueAt       time.Time
	// Blocking reports whether the exception's status is one the close
	// policy treats as holding the date (open, owned, pending_approval).
	Blocking    bool
	Overridable bool
	// Recurrence is how many exceptions this partner has produced in this
	// classification, all time, any status — including this one.
	Recurrence int
}

// Factor is one row of the breakdown: the raw observation, how it scaled
// into [0,1], the weight applied, and the product.
type Factor struct {
	Name         string  `json:"name"`
	Raw          string  `json:"raw"`
	Scaled       float64 `json:"scaled"`
	Weight       float64 `json:"weight"`
	Contribution float64 `json:"contribution"`
}

// Explanation is a scored exception with its breakdown.
type Explanation struct {
	ExceptionID string   `json:"exception_id"`
	Score       float64  `json:"score"`
	Share       float64  `json:"share"` // Score / Config.MaxScore, in [0,1]
	Factors     []Factor `json:"factors"`
	ConfigHash  string   `json:"config_hash"`
}

// Score applies the model to one exception as of now.
func Score(c Config, in Inputs, now time.Time) Explanation {
	abs := in.Amount
	if abs.Cmp(money.Zero) < 0 {
		abs = abs.Neg()
	}
	value := clamp01(float64(abs.Paise()) / float64(c.ValueCap.Paise()))

	ageHours := now.Sub(in.DetectedAt).Hours()
	if ageHours < 0 {
		ageHours = 0
	}
	age := clamp01(ageHours / c.AgeCapHours)
	breached := now.After(in.SLADueAt)
	if breached && age < c.SLABreachFloor {
		age = c.SLABreachFloor
	}

	impact := c.CustomerImpact[in.Classification]
	regulatory := c.RegulatoryRelevance[in.Classification]

	var closeDep float64
	var closeRaw string
	switch {
	case !in.Blocking:
		closeDep, closeRaw = c.CloseReleased, "released"
	case !in.Overridable:
		closeDep, closeRaw = c.CloseNonOverrid, "blocking, not overridable"
	default:
		closeDep, closeRaw = c.CloseOverrid, "blocking, overridable"
	}

	rec := 0.0
	if in.Recurrence > 1 {
		rec = clamp01(float64(in.Recurrence-1) / c.RecurrenceCap)
	}

	ageRaw := fmt.Sprintf("%.1fh", ageHours)
	if breached {
		ageRaw += " (SLA breached)"
	}
	scaled := map[string]struct {
		raw string
		v   float64
	}{
		"value":                {abs.String() + " INR", value},
		"age":                  {ageRaw, age},
		"customer_impact":      {in.Classification, impact},
		"close_dependency":     {closeRaw, closeDep},
		"recurrence":           {fmt.Sprintf("%d of this class from this partner", in.Recurrence), rec},
		"regulatory_relevance": {in.Classification, regulatory},
	}

	ex := Explanation{ExceptionID: in.ExceptionID, ConfigHash: c.Hash}
	for _, name := range Factors {
		w := c.Weights[name]
		s := scaled[name]
		f := Factor{Name: name, Raw: s.raw, Scaled: s.v, Weight: w, Contribution: w * s.v}
		ex.Factors = append(ex.Factors, f)
		ex.Score += f.Contribution
	}
	if m := c.MaxScore(); m > 0 {
		ex.Share = ex.Score / m
	}
	return ex
}

// Rank orders explanations for the queue: highest score first, ties broken
// by exception id so the order is total and reproducible.
func Rank(exs []Explanation) {
	sort.SliceStable(exs, func(i, j int) bool {
		if exs[i].Score != exs[j].Score {
			return exs[i].Score > exs[j].Score
		}
		return exs[i].ExceptionID < exs[j].ExceptionID
	})
}

// Comparison answers brief §7's "why this one is above that one": the
// score difference, decomposed by factor, largest absolute driver first.
type Comparison struct {
	Above      string  `json:"above"`
	Below      string  `json:"below"`
	Delta      float64 `json:"delta"`
	ByFactor   []Delta `json:"by_factor"`
	ConfigHash string  `json:"config_hash"`
	Summary    string  `json:"summary"`
}

// Delta is one factor's share of the difference between two rows.
type Delta struct {
	Name         string  `json:"name"`
	AboveRaw     string  `json:"above_raw"`
	BelowRaw     string  `json:"below_raw"`
	Contribution float64 `json:"contribution"` // above's contribution minus below's
}

// Compare explains a relative to b. It does not assume a outranks b: if it
// does not, Delta is negative and the summary says so.
func Compare(a, b Explanation) Comparison {
	cmp := Comparison{Above: a.ExceptionID, Below: b.ExceptionID, Delta: a.Score - b.Score, ConfigHash: a.ConfigHash}
	byName := map[string]Factor{}
	for _, f := range b.Factors {
		byName[f.Name] = f
	}
	for _, fa := range a.Factors {
		fb := byName[fa.Name]
		cmp.ByFactor = append(cmp.ByFactor, Delta{
			Name: fa.Name, AboveRaw: fa.Raw, BelowRaw: fb.Raw, Contribution: fa.Contribution - fb.Contribution,
		})
	}
	sort.SliceStable(cmp.ByFactor, func(i, j int) bool {
		ai, aj := cmp.ByFactor[i].Contribution, cmp.ByFactor[j].Contribution
		if ai < 0 {
			ai = -ai
		}
		if aj < 0 {
			aj = -aj
		}
		return ai > aj
	})

	if cmp.Delta == 0 {
		cmp.Summary = fmt.Sprintf("%s and %s score identically (%.4f); order is by exception id.", a.ExceptionID, b.ExceptionID, a.Score)
		return cmp
	}
	top := cmp.ByFactor[0]
	verb := "above"
	if cmp.Delta < 0 {
		verb = "below"
	}
	cmp.Summary = fmt.Sprintf("%s ranks %s %s by %.4f; the largest driver is %s (%+.4f: %s vs %s).",
		a.ExceptionID, verb, b.ExceptionID, absf(cmp.Delta), top.Name, top.Contribution, top.AboveRaw, top.BelowRaw)
	return cmp
}

func clamp01(f float64) float64 {
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

func absf(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}
