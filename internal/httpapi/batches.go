package httpapi

import (
	"net/http"
	"time"
)

type batchRow struct {
	BatchKey               string  `json:"batch_key"`
	BatchID                string  `json:"batch_id"`
	Partner                string  `json:"partner"`
	Source                 string  `json:"source"`
	BusinessDate           *string `json:"business_date"`
	ReceivedCount          int     `json:"received_count"`
	ReceivedINR            string  `json:"received_inr"`
	AcceptedCount          int     `json:"accepted_count"`
	AcceptedINR            string  `json:"accepted_inr"`
	QuarantinedCount       int     `json:"quarantined_count"`
	ControlTotalAssertable bool    `json:"control_total_assertable"`
	ControlTotalOK         *bool   `json:"control_total_ok"`
	Sealed                 bool    `json:"sealed"`
}

// handleBatches serves the ingestion log: every sealed and unsealed batch,
// with quarantine counts and the declared-vs-received control-total verdict
// shown honestly — a batch with no declared total is never reported as
// balanced (source_batch.control_total_assertable = false).
func (s *Server) handleBatches(w http.ResponseWriter, r *http.Request) {
	rows, err := s.pool.Query(r.Context(), `
		SELECT batch_key, batch_id, partner_code, source_system, business_date,
		       received_count, received_total::text, accepted_count, accepted_total::text,
		       quarantined_count, control_total_assertable, control_total_ok, sealed
		FROM source_batch
		ORDER BY partner_code, source_system, batch_id`)
	if err != nil {
		s.log.Error("reading batches", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read batches")
		return
	}
	defer rows.Close()

	batches := []batchRow{}
	for rows.Next() {
		var b batchRow
		var date *time.Time
		if err := rows.Scan(&b.BatchKey, &b.BatchID, &b.Partner, &b.Source, &date,
			&b.ReceivedCount, &b.ReceivedINR, &b.AcceptedCount, &b.AcceptedINR,
			&b.QuarantinedCount, &b.ControlTotalAssertable, &b.ControlTotalOK, &b.Sealed); err != nil {
			s.log.Error("scanning batch row", "error", err)
			writeError(w, http.StatusInternalServerError, "could not read batches")
			return
		}
		if date != nil {
			ds := date.Format("2006-01-02")
			b.BusinessDate = &ds
		}
		batches = append(batches, b)
	}
	if err := rows.Err(); err != nil {
		s.log.Error("reading batches", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read batches")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"batches": batches})
}

type quarantineRow struct {
	QuarantineID  int64     `json:"quarantine_id"`
	ReasonCode    string    `json:"reason_code"`
	Detail        string    `json:"detail"`
	RawLocation   string    `json:"raw_location"`
	RawLine       string    `json:"raw_line"`
	QuarantinedAt time.Time `json:"quarantined_at"`
}

// handleBatchQuarantine serves the quarantine rows for one batch, raw line
// included — the evidence of what a partner actually sent, never discarded
// even when it could not be used.
func (s *Server) handleBatchQuarantine(w http.ResponseWriter, r *http.Request) {
	batchKey := r.PathValue("batch_key")
	rows, err := s.pool.Query(r.Context(), `
		SELECT quarantine_id, reason_code, detail, raw_location, raw_line, quarantined_at
		FROM quarantine WHERE batch_key = $1 ORDER BY quarantine_id`, batchKey)
	if err != nil {
		s.log.Error("reading quarantine", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read quarantine")
		return
	}
	defer rows.Close()

	out := []quarantineRow{}
	for rows.Next() {
		var q quarantineRow
		if err := rows.Scan(&q.QuarantineID, &q.ReasonCode, &q.Detail, &q.RawLocation, &q.RawLine, &q.QuarantinedAt); err != nil {
			s.log.Error("scanning quarantine row", "error", err)
			writeError(w, http.StatusInternalServerError, "could not read quarantine")
			return
		}
		out = append(out, q)
	}
	writeJSON(w, http.StatusOK, map[string]any{"quarantine": out})
}
