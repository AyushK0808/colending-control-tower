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
	Canonical      Canonical      `json:"canonical"`
	Matching       Matching       `json:"matching"`
}

// Matching carries the thresholds that decide when a composite candidate is
// accepted rather than merely arithmetically plausible.
//
// Brief §6: "arithmetic sum is necessary but not sufficient." These values are
// what makes that sentence enforceable rather than aspirational — they are the
// difference between a matcher that would accept a decoy sum-match and one
// that does not.
type Matching struct {
	// WindowDays is how many business dates on either side of an event's own
	// date still count as the same reconciliation window for level 1 and
	// level 2 candidate selection.
	WindowDays int `json:"window_days"`
	// MaxFanOut bounds how many legs a composite candidate set may contain
	// before the search abandons it. This is what stops subset-sum from
	// going quadratic on a misconfigured population.
	MaxFanOut int `json:"max_fan_out"`
	// UnreferencedCorroborationMaxFanOut bounds accepted fan-out for a
	// composite with no leg carrying the instruction reference. Above it, a
	// sum-only match is declined and, if the arithmetic still held, reported
	// unresolved with a POSSIBLE_COMPOSITE hint rather than accepted.
	UnreferencedCorroborationMaxFanOut int `json:"unreferenced_corroboration_max_fan_out"`
	// Level4 carries brief §6 level 4's probable-matching model and
	// thresholds. Disabled by default: the zero value has Enabled=false, so a
	// ruleset file that omits this section entirely (every file before M11)
	// decodes to "level 4 off", not to a validation error.
	Level4 Level4Config `json:"level4"`
}

// Level4Config is brief §6 level 4's probable-matching configuration: a
// logistic model's weights and bias, and the two thresholds that decide
// auto-accept vs. propose vs. unresolved. It lives here, not in Go code,
// because it is exactly the kind of value the brief's model-risk section
// asks to be "a documented, approved policy threshold" — changeable only
// through `ctl ruleset activate --actor <you>`, the same audited path as
// every other financial rule, never a constant a code change could alter
// unreviewed.
type Level4Config struct {
	// Enabled defaults to false (the zero value). Phase 1 must remain fully
	// reproducible with level 4 off — every existing ruleset file, which
	// carries no `level4` key at all, decodes to exactly that.
	Enabled bool `json:"enabled"`
	// AcceptThreshold: score at or above this auto-accepts, still tagged
	// L4_PROBABLE everywhere so it is never mistaken for a Phase 1 match.
	AcceptThreshold float64 `json:"accept_threshold"`
	// ProposeThreshold: score at or above this and below AcceptThreshold
	// becomes a match_proposal, requiring an approver's explicit
	// confirmation before it can ever enter match_member.
	ProposeThreshold float64 `json:"propose_threshold"`
	// Weights is the trained logistic-regression coefficient per feature —
	// see match.FeatureNames for the closed, ordered set of keys this may
	// use. Displaying this map alongside a score is brief §6's "showing
	// score, contributing fields, and threshold" requirement.
	Weights map[string]float64 `json:"weights"`
	Bias    float64            `json:"bias"`
	// MaxPartitionCandidates bounds how many unresolved events one
	// (partner, business_date) partition may contribute to level 4's
	// pairwise search; a larger partition is skipped and reported. Zero
	// means the default (DefaultLevel4MaxPartitionCandidates). It was a code
	// constant of 60 until the M14 cold run showed every real partition
	// exceeds that after a full day's run — a bound on a financial rule's
	// reach belongs in the ruleset, where raising it is an audited
	// activation rather than a code change.
	MaxPartitionCandidates int `json:"max_partition_candidates"`
}

// DefaultLevel4MaxPartitionCandidates applies when
// matching.level4.max_partition_candidates is omitted or zero. 200 covers
// the unresolved population of one partner-day at Seed A/B/C volume
// (66–111 observed) with headroom, at a worst case of ~20 000 cheap
// pairwise feature evaluations per partition.
const DefaultLevel4MaxPartitionCandidates = 200

// Canonical carries the decisions that turn a source record into a canonical
// event: how a customer surrogate is derived when no source supplies one, and
// how each source's status vocabulary maps onto the canonical one.
//
// Both are here rather than in code because both are assumptions about
// somebody else's data. An assumption that can regroup records or change
// whether money is counted as moved is a versioned decision, and the hash of
// this file is what every canonical row is stamped with.
type Canonical struct {
	// CustomerKeyFields names the canonical fields concatenated to derive the
	// surrogate. A record missing any of them gets no surrogate at all —
	// never one derived from a partial key, which would silently merge
	// unrelated customers.
	CustomerKeyFields []string `json:"customer_key_fields"`
	// StatusMap is source system -> source status -> canonical status.
	StatusMap map[string]map[string]string `json:"status_map"`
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
	if len(r.Canonical.CustomerKeyFields) == 0 {
		return Rules{}, fmt.Errorf("ruleset: canonical.customer_key_fields is required — " +
			"brief §5 requires a customer surrogate and no source contract supplies one, " +
			"so the derivation inputs must be stated explicitly")
	}
	for source, m := range r.Canonical.StatusMap {
		for from, to := range m {
			switch to {
			case "SUCCESS", "PENDING", "FAILED", "REVERSED":
			default:
				return Rules{}, fmt.Errorf("ruleset: canonical.status_map.%s maps %q to %q, "+
					"which is not one of SUCCESS, PENDING, FAILED, REVERSED", source, from, to)
			}
		}
	}
	if r.Matching.WindowDays < 0 {
		return Rules{}, fmt.Errorf("ruleset: matching.window_days must not be negative")
	}
	if r.Matching.MaxFanOut < 2 {
		return Rules{}, fmt.Errorf("ruleset: matching.max_fan_out must be at least 2 — " +
			"a composite by definition has more than one leg")
	}
	if r.Matching.UnreferencedCorroborationMaxFanOut < 0 {
		return Rules{}, fmt.Errorf("ruleset: matching.unreferenced_corroboration_max_fan_out must not be negative")
	}
	if r.Matching.UnreferencedCorroborationMaxFanOut > r.Matching.MaxFanOut {
		return Rules{}, fmt.Errorf("ruleset: matching.unreferenced_corroboration_max_fan_out (%d) exceeds "+
			"matching.max_fan_out (%d) — a corroboration bound looser than the search bound would accept "+
			"candidates the search never looked for", r.Matching.UnreferencedCorroborationMaxFanOut, r.Matching.MaxFanOut)
	}
	if r.Matching.Level4.Enabled {
		l4 := r.Matching.Level4
		if l4.ProposeThreshold <= 0 || l4.ProposeThreshold >= 1 {
			return Rules{}, fmt.Errorf("ruleset: matching.level4.propose_threshold must be in (0,1), got %v", l4.ProposeThreshold)
		}
		if l4.AcceptThreshold <= l4.ProposeThreshold || l4.AcceptThreshold > 1 {
			return Rules{}, fmt.Errorf("ruleset: matching.level4.accept_threshold (%v) must be greater than "+
				"propose_threshold (%v) and at most 1", l4.AcceptThreshold, l4.ProposeThreshold)
		}
		if len(l4.Weights) == 0 {
			return Rules{}, fmt.Errorf("ruleset: matching.level4.enabled=true requires a trained weights map")
		}
		if l4.MaxPartitionCandidates < 0 {
			return Rules{}, fmt.Errorf("ruleset: matching.level4.max_partition_candidates must not be negative, got %d", l4.MaxPartitionCandidates)
		}
	}
	return r, nil
}
