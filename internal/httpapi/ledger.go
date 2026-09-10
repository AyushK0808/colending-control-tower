package httpapi

import (
	"net/http"
	"time"
)

// batchLedgerRow is one row of the control equation, per batch — the same
// shape `ctl reconcile` prints, read back from control_total_snapshot rather
// than recomputed, so the UI and the CLI are provably looking at the same
// numbers.
type batchLedgerRow struct {
	BatchKey         string    `json:"batch_key"`
	Partner          string    `json:"partner"`
	Source           string    `json:"source"`
	AcceptedCount    int       `json:"accepted_count"`
	AcceptedINR      string    `json:"accepted_inr"`
	QuarantinedCount int       `json:"quarantined_count"`
	MatchedCount     int       `json:"matched_count"`
	MatchedINR       string    `json:"matched_inr"`
	PendingCount     int       `json:"pending_count"`
	PendingINR       string    `json:"pending_inr"`
	UnresolvedCount  int       `json:"unresolved_count"`
	UnresolvedINR    string    `json:"unresolved_inr"`
	ReversalCount    int       `json:"reversal_count"`
	ReversalINR      string    `json:"reversal_inr"`
	UnaccountedCount int       `json:"unaccounted_count"`
	UnaccountedINR   string    `json:"unaccounted_inr"`
	SnapshottedAt    time.Time `json:"snapshotted_at"`
}

// handleLedger serves the control equation as the hero: the most recent
// control_total_snapshot row per batch, so every term on screen is the exact
// figure a reconciliation run committed, never recomputed on the fly by the
// UI in a way that could silently drift from what was actually decided.
func (s *Server) handleLedger(w http.ResponseWriter, r *http.Request) {
	rows, err := s.pool.Query(r.Context(), `
		SELECT DISTINCT ON (cts.batch_key)
		       cts.batch_key, sb.partner_code, sb.source_system,
		       cts.accepted_count, cts.accepted_total::text, cts.quarantined_count,
		       cts.matched_count, cts.matched_total::text,
		       cts.pending_count, cts.pending_total::text,
		       cts.unresolved_count, cts.unresolved_total::text,
		       cts.reversal_count, cts.reversal_total::text,
		       cts.unaccounted_count, cts.unaccounted_total::text,
		       cts.snapshotted_at
		FROM control_total_snapshot cts
		JOIN source_batch sb ON sb.batch_key = cts.batch_key
		ORDER BY cts.batch_key, cts.snapshotted_at DESC`)
	if err != nil {
		s.log.Error("reading ledger", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the ledger")
		return
	}
	defer rows.Close()

	batches := []batchLedgerRow{}
	var totalAccepted, totalMatched, totalPending, totalUnresolved, totalUnaccounted int
	for rows.Next() {
		var b batchLedgerRow
		if err := rows.Scan(&b.BatchKey, &b.Partner, &b.Source,
			&b.AcceptedCount, &b.AcceptedINR, &b.QuarantinedCount,
			&b.MatchedCount, &b.MatchedINR, &b.PendingCount, &b.PendingINR,
			&b.UnresolvedCount, &b.UnresolvedINR, &b.ReversalCount, &b.ReversalINR,
			&b.UnaccountedCount, &b.UnaccountedINR, &b.SnapshottedAt); err != nil {
			s.log.Error("scanning ledger row", "error", err)
			writeError(w, http.StatusInternalServerError, "could not read the ledger")
			return
		}
		totalAccepted += b.AcceptedCount
		totalMatched += b.MatchedCount
		totalPending += b.PendingCount
		totalUnresolved += b.UnresolvedCount
		totalUnaccounted += b.UnaccountedCount
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		s.log.Error("reading ledger", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the ledger")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"batches": batches,
		"totals": map[string]any{
			"accepted_count":    totalAccepted,
			"matched_count":     totalMatched,
			"pending_count":     totalPending,
			"unresolved_count":  totalUnresolved,
			"unaccounted_count": totalUnaccounted,
			"balanced":          totalUnaccounted == 0,
		},
		"query": `SELECT DISTINCT ON (batch_key) * FROM control_total_snapshot ORDER BY batch_key, snapshotted_at DESC`,
	})
}
