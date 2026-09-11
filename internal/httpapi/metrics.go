package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// requestCounters are the process-lifetime HTTP counters /metrics exposes.
// They are plain atomics, not a metrics library: brief §3/§13 ask for "a
// handful of counters", and a dependency is not proportionate to that.
type requestCounters struct {
	total  atomic.Uint64
	errors atomic.Uint64 // 5xx responses
}

// handleMetrics serves counters and gauges in the Prometheus text exposition
// format, hand-rolled — no client library, per brief §7's "no dependency
// needed for a handful of counters".
//
// Unauthenticated by design, like /healthz and /readyz: a scrape target that
// needs a session cookie is a scrape target that will not be scraped.
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	dbUp := 1
	if err := s.pool.Ping(ctx); err != nil {
		dbUp = 0
	}

	fmt.Fprintf(w, "# HELP colending_http_requests_total Total HTTP requests served since process start.\n")
	fmt.Fprintf(w, "# TYPE colending_http_requests_total counter\n")
	fmt.Fprintf(w, "colending_http_requests_total %d\n\n", s.counters.total.Load())

	fmt.Fprintf(w, "# HELP colending_http_request_errors_total Total HTTP requests that returned a 5xx status since process start.\n")
	fmt.Fprintf(w, "# TYPE colending_http_request_errors_total counter\n")
	fmt.Fprintf(w, "colending_http_request_errors_total %d\n\n", s.counters.errors.Load())

	fmt.Fprintf(w, "# HELP colending_db_up Whether the database is reachable from this process (1) or not (0).\n")
	fmt.Fprintf(w, "# TYPE colending_db_up gauge\n")
	fmt.Fprintf(w, "colending_db_up %d\n\n", dbUp)

	// AI counters need no database; they are reported even in degraded mode.
	s.writeAIMetrics(w)

	if dbUp == 0 {
		// Degraded mode: the process is still up and still answers /metrics —
		// brief §8's degraded-mode control — it just cannot report the
		// database-backed gauges below.
		return
	}

	fmt.Fprintf(w, "# HELP colending_audit_log_rows_total Total rows in the global audit chain.\n")
	fmt.Fprintf(w, "# TYPE colending_audit_log_rows_total counter\n")
	if n, err := s.scalar(ctx, `SELECT count(*) FROM audit_log`); err == nil {
		fmt.Fprintf(w, "colending_audit_log_rows_total %d\n\n", n)
	}

	fmt.Fprintf(w, "# HELP colending_exceptions_open Open exceptions by status.\n")
	fmt.Fprintf(w, "# TYPE colending_exceptions_open gauge\n")
	rows, err := s.pool.Query(ctx, `SELECT status, count(*) FROM exception GROUP BY status ORDER BY status`)
	if err == nil {
		for rows.Next() {
			var status string
			var n int64
			if rows.Scan(&status, &n) == nil {
				fmt.Fprintf(w, "colending_exceptions_open{status=%q} %d\n", status, n)
			}
		}
		rows.Close()
	}
	fmt.Fprintf(w, "\n")

	fmt.Fprintf(w, "# HELP colending_exceptions_open_inr_total Open exception INR exposure by status.\n")
	fmt.Fprintf(w, "# TYPE colending_exceptions_open_inr_total gauge\n")
	rows2, err := s.pool.Query(ctx, `SELECT status, coalesce(sum(amount),0)::text FROM exception GROUP BY status ORDER BY status`)
	if err == nil {
		for rows2.Next() {
			var status, total string
			if rows2.Scan(&status, &total) == nil {
				fmt.Fprintf(w, "colending_exceptions_open_inr_total{status=%q} %s\n", status, total)
			}
		}
		rows2.Close()
	}
}

func (s *Server) scalar(ctx context.Context, sql string) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, sql).Scan(&n)
	return n, err
}
