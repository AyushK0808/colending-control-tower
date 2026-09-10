package exception

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// OwnershipEntry is one row of config/ownership.yaml, reproducing brief §7's
// ownership table.
type OwnershipEntry struct {
	Classification Classification `yaml:"classification"`
	Owner          string         `yaml:"owner"`
	NextAction     string         `yaml:"next_action"`
	EscalationPath string         `yaml:"escalation_path"`
	SLAHours       int            `yaml:"sla_hours"`
	// Overridable is false only for control_total_mismatch, per brief §7's
	// instruction verbatim: "Control-total mismatch -> Finance; close remains
	// blocked." Every override path checks this flag; none may route around
	// it.
	Overridable bool `yaml:"overridable"`
}

// OwnershipTable is the parsed, hashed form of config/ownership.yaml.
type OwnershipTable struct {
	Name    string
	Hash    string
	Entries map[Classification]OwnershipEntry
}

type ownershipFile struct {
	Name    string           `yaml:"name"`
	Classes []OwnershipEntry `yaml:"classes"`
}

// LoadOwnership reads and validates the ownership routing file. Every
// classification in the closed vocabulary must have exactly one entry —
// generating an exception under a classification the file does not route is
// a configuration bug, not something to default silently.
func LoadOwnership(path string) (OwnershipTable, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return OwnershipTable{}, fmt.Errorf("exception: reading %s: %w", path, err)
	}
	var f ownershipFile
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return OwnershipTable{}, fmt.Errorf("exception: parsing %s: %w", path, err)
	}
	if f.Name == "" {
		return OwnershipTable{}, fmt.Errorf("exception: %s: a top-level `name` is required", path)
	}

	sum := sha256.Sum256(body)
	table := OwnershipTable{
		Name:    f.Name,
		Hash:    hex.EncodeToString(sum[:]),
		Entries: make(map[Classification]OwnershipEntry, len(f.Classes)),
	}
	for i, e := range f.Classes {
		if e.Classification == "" {
			return OwnershipTable{}, fmt.Errorf("exception: %s: entry %d has no classification", path, i)
		}
		if e.Owner == "" {
			return OwnershipTable{}, fmt.Errorf("exception: %s: %s has no owner", path, e.Classification)
		}
		if e.SLAHours <= 0 {
			return OwnershipTable{}, fmt.Errorf("exception: %s: %s has a non-positive sla_hours", path, e.Classification)
		}
		if _, dup := table.Entries[e.Classification]; dup {
			return OwnershipTable{}, fmt.Errorf("exception: %s: classification %s is declared twice", path, e.Classification)
		}
		table.Entries[e.Classification] = e
	}
	for _, c := range Classifications() {
		if _, ok := table.Entries[c]; !ok {
			return OwnershipTable{}, fmt.Errorf("exception: %s: no ownership entry for classification %q", path, c)
		}
	}
	return table, nil
}

// For resolves the ownership entry for a classification. Callers only ever
// pass a value from Classifications(), and LoadOwnership already refused to
// load a file missing one, so this cannot miss in practice — but it returns
// ok=false rather than panicking, because a config file is not a place to
// trust blindly at runtime.
func (t OwnershipTable) For(class Classification) (OwnershipEntry, bool) {
	e, ok := t.Entries[class]
	return e, ok
}
