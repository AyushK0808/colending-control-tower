package ruleset

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Rules is the typed view of a ruleset's canonical JSON.
//
// The registry stores the ruleset as canonical JSON and identifies it by the
// hash of those bytes; this type is how the rest of the system reads the
// values without re-parsing YAML. Decoding is strict — an unknown key is an
// error — so a typo in a threshold name fails at activation rather than
// silently leaving the default in force and changing a financial outcome.
type Rules struct {
	Name           string         `json:"name"`
	Reconciliation Reconciliation `json:"reconciliation"`
}

// Reconciliation carries the values that decide which business date a record
// belongs to and how long an absent counterpart may stay pending.
type Reconciliation struct {
	// Timezone is the IANA zone the business date is computed in. Never
	// system-local: a reviewer in another zone must get the same answer.
	Timezone string `json:"timezone"`
	// DailyCutoff is "HH:MM" local. A record whose event time is at or after
	// the cut-off belongs to the next business date.
	DailyCutoff string `json:"daily_cutoff"`
	// GraceMinutes is how long past the cut-off an absent counterpart stays
	// pending rather than becoming unresolved.
	GraceMinutes int `json:"grace_minutes"`
}

// Location resolves the configured timezone.
func (r Reconciliation) Location() (*time.Location, error) {
	if r.Timezone == "" {
		return nil, fmt.Errorf("ruleset: reconciliation.timezone is required")
	}
	loc, err := time.LoadLocation(r.Timezone)
	if err != nil {
		return nil, fmt.Errorf("ruleset: reconciliation.timezone %q: %w", r.Timezone, err)
	}
	return loc, nil
}

// CutoffMinute returns the cut-off as minutes since local midnight.
//
// The value is quoted in YAML deliberately: an unquoted 18:00 parses as the
// YAML 1.1 sexagesimal integer 1080 in some parsers, which would silently
// move every record's business date.
func (r Reconciliation) CutoffMinute() (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(r.DailyCutoff, "%d:%d", &h, &m); err != nil {
		return 0, fmt.Errorf("ruleset: reconciliation.daily_cutoff %q is not HH:MM — quote it in YAML", r.DailyCutoff)
	}
	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("ruleset: reconciliation.daily_cutoff %q is out of range", r.DailyCutoff)
	}
	return h*60 + m, nil
}

// Rules decodes the spec's canonical JSON into the typed view.
func (s Spec) Rules() (Rules, error) {
	return decodeRules(s.Canonical, s.SourcePath)
}

// ActiveRules returns the typed view of the currently active ruleset,
// together with its hash — the rule_version every decision taken under it is
// stamped with.
func ActiveRules(ctx context.Context, pool *pgxpool.Pool) (Rules, string, error) {
	var hash string
	var canonical []byte
	err := pool.QueryRow(ctx, `SELECT config_hash, canonical FROM ruleset WHERE active`).Scan(&hash, &canonical)
	if err == pgx.ErrNoRows {
		return Rules{}, "", fmt.Errorf("ruleset: none is active — run `ctl ruleset activate --file config/ruleset.baseline.yaml --actor <you>`")
	}
	if err != nil {
		return Rules{}, "", fmt.Errorf("ruleset: reading active ruleset: %w", err)
	}
	rules, err := decodeRules(canonical, "the active ruleset")
	return rules, hash, err
}

func decodeRules(canonical []byte, source string) (Rules, error) {
	var r Rules
	dec := json.NewDecoder(bytes.NewReader(canonical))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Rules{}, fmt.Errorf("ruleset: %s: %w", source, err)
	}
	if _, err := r.Reconciliation.Location(); err != nil {
		return Rules{}, err
	}
	if _, err := r.Reconciliation.CutoffMinute(); err != nil {
		return Rules{}, err
	}
	if r.Reconciliation.GraceMinutes < 0 {
		return Rules{}, fmt.Errorf("ruleset: reconciliation.grace_minutes must not be negative")
	}
	return r, nil
}
