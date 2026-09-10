package match

import (
	"fmt"
	"time"

	"colending/internal/canonical"
)

// evaluateTiming is level 3: anything still unmatched after levels 1 and 2
// is checked against the simulated clock. Inside cut-off plus grace of its
// own business date, it is pending — not an exception yet, the absence may
// still resolve itself as more feeds arrive. Past it, it becomes unresolved
// and falls through to level 5.
//
// This applies uniformly to every source, not just originator instructions:
// an orphan reversal (a bank record with no originating instruction anywhere)
// is exactly as "absent a counterpart" as a missing settlement leg is, and it
// is given the same grace before being called unresolved.
func (r *runner) evaluateTiming(events []canonical.Event) {
	for _, e := range events {
		if r.matched[e.CanonicalID] {
			continue
		}
		expiresAt, err := r.expiryFor(e.BusinessDate)
		if err != nil {
			// A business date the active ruleset's zone cannot parse is a
			// configuration problem, not a per-record one; evaluateTiming
			// has no error return, so the record is left exactly where it
			// was for this run rather than silently misfiled — the caller's
			// own validation of the ruleset should have caught this already.
			continue
		}

		if r.now.Before(expiresAt) {
			r.result.Pending = append(r.result.Pending, PendingState{CanonicalID: e.CanonicalID, ExpiresAt: expiresAt})
			r.decline(SubjectCanonicalEvent, e.CanonicalID, LevelTiming, DecisionPending,
				fmt.Sprintf("no accepted match yet; inside the %s grace window past the %s cut-off for business date %s, expires %s",
					r.grace, formatCutoff(r.cutoff), e.BusinessDate, expiresAt.UTC().Format(time.RFC3339)),
				map[string]any{"business_date": e.BusinessDate, "expires_at": expiresAt.UTC().Format(time.RFC3339)})
			continue
		}

		r.result.Unresolved = append(r.result.Unresolved, UnresolvedState{CanonicalID: e.CanonicalID})
		r.decline(SubjectCanonicalEvent, e.CanonicalID, LevelUnresolved, DecisionUnresolved,
			fmt.Sprintf("no accepted match found by any level, and the grace window past business date %s's cut-off has elapsed (expired %s)",
				e.BusinessDate, expiresAt.UTC().Format(time.RFC3339)),
			map[string]any{"business_date": e.BusinessDate, "expired_at": expiresAt.UTC().Format(time.RFC3339)})
	}
}

// expiryFor returns the instant business date bd's grace window closes: the
// configured cut-off, on bd itself, in the reconciliation timezone, plus the
// configured grace duration.
//
// The cut-off for bd is deliberately bd's own 18:00, not the moment a record
// arrived: a record's business date already accounts for the cut-off rule
// during ingestion (anything at or after 18:00 local rolls to the next
// date), so re-applying the same boundary here — rather than, say, adding 24h
// from midnight — keeps one definition of "the cut-off" instead of two that
// could drift apart.
func (r *runner) expiryFor(businessDate string) (time.Time, error) {
	d, err := time.ParseInLocation("2006-01-02", businessDate, r.loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("match: business_date %q: %w", businessDate, err)
	}
	cutoff := d.Add(time.Duration(r.cutoff) * time.Minute)
	return cutoff.Add(r.grace), nil
}

func formatCutoff(minute int) string {
	return fmt.Sprintf("%02d:%02d", minute/60, minute%60)
}
