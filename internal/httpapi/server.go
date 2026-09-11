package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/assist"
	"colending/internal/audit"
	"colending/internal/authz"
	"colending/internal/buildinfo"
	"colending/internal/llm"
)

// Server owns the HTTP surface.
type Server struct {
	pool     *pgxpool.Pool
	users    *authz.PostgresProvider
	tokens   *authz.TokenIssuer
	log      *slog.Logger
	throttle *loginThrottle
	counters *requestCounters

	// ai is the M12 assist service. Never nil: with no option given it wraps
	// the null provider, so every AI route answers "disabled" rather than
	// panicking.
	ai        *assist.Service
	aiTimeout time.Duration

	handler http.Handler
}

// New wires the server. The routing table below is the authorisation policy:
// every API route states the permission it demands, so a route added without
// one is visible in review rather than silently public.
func New(pool *pgxpool.Pool, users *authz.PostgresProvider, tokens *authz.TokenIssuer, log *slog.Logger, opts ...Option) *Server {
	s := &Server{
		pool:      pool,
		users:     users,
		tokens:    tokens,
		log:       log,
		throttle:  newLoginThrottle(),
		counters:  &requestCounters{},
		ai:        assist.New(llm.Null{}),
		aiTimeout: 20 * time.Second,
	}
	for _, opt := range opts {
		opt(s)
	}

	mux := http.NewServeMux()

	// Liveness, readiness and metrics. Unauthenticated by design: a health
	// probe or scrape target that needs a credential is one that will page
	// you at 3am for the wrong reason.
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /metrics", s.handleMetrics)

	// Session.
	mux.HandleFunc("POST /api/auth/login", requireJSON(s.handleLogin))
	mux.HandleFunc("POST /api/auth/logout", s.requireAuth(s.handleLogout))
	mux.HandleFunc("GET /api/auth/me", s.requireAuth(s.handleMe))

	// Read surface. Available to every authenticated role, auditor included.
	mux.HandleFunc("GET /api/users", s.requirePermission(authz.PermRead, s.handleListUsers))
	mux.HandleFunc("GET /api/audit", s.requirePermission(authz.PermRead, s.handleAuditList))
	mux.HandleFunc("GET /api/audit/verify", s.requirePermission(authz.PermRead, s.handleAuditVerify))

	// Exception queue. Read is available to every authenticated role;
	// commenting and claiming are operator actions; overriding is available to
	// any actor holding PermAct, and Override itself enforces segregation of
	// duties above the configured exposure threshold. Close is PermClose only
	// — the approver role — because a close decision is exactly the kind of
	// material action brief §8 reserves for it.
	mux.HandleFunc("GET /api/exceptions", s.requirePermission(authz.PermRead, s.handleExceptionsList))
	mux.HandleFunc("GET /api/exceptions/{id}", s.requirePermission(authz.PermRead, s.handleExceptionDetail))
	mux.HandleFunc("POST /api/exceptions/{id}/comment", requireJSON(s.requirePermission(authz.PermAct, s.handleExceptionComment)))
	mux.HandleFunc("POST /api/exceptions/{id}/override", requireJSON(s.requirePermission(authz.PermAct, s.handleExceptionOverride)))
	mux.HandleFunc("POST /api/close", requireJSON(s.requirePermission(authz.PermClose, s.handleClose)))

	// AI assist (M12). Reads only: narration and clustering take what the
	// engine recorded and return labelled text. The literal /clusters path
	// wins over /{id} under the standard mux's specificity rule.
	mux.HandleFunc("GET /api/ai/status", s.requirePermission(authz.PermRead, s.handleAIStatus))
	mux.HandleFunc("GET /api/exceptions/clusters", s.requirePermission(authz.PermRead, s.handleExceptionClusters))
	mux.HandleFunc("GET /api/exceptions/{id}/narrative", s.requirePermission(authz.PermRead, s.handleExceptionNarrative))

	// Prioritisation and portfolio insight (M13). Reads only; the model is
	// re-read from config/priority.yaml on every request.
	mux.HandleFunc("GET /api/exceptions/ranked", s.requirePermission(authz.PermRead, s.handleExceptionsRanked))
	mux.HandleFunc("GET /api/exceptions/compare", s.requirePermission(authz.PermRead, s.handleExceptionCompare))
	mux.HandleFunc("GET /api/trends/partners", s.requirePermission(authz.PermRead, s.handlePartnerTrends))

	// Ledger, batches and the evaluation scorecard — read surface, available
	// to every authenticated role.
	mux.HandleFunc("GET /api/ledger", s.requirePermission(authz.PermRead, s.handleLedger))
	mux.HandleFunc("GET /api/batches", s.requirePermission(authz.PermRead, s.handleBatches))
	mux.HandleFunc("GET /api/batches/{batch_key}/quarantine", s.requirePermission(authz.PermRead, s.handleBatchQuarantine))
	mux.HandleFunc("GET /api/scorecard", s.requirePermission(authz.PermRead, s.handleScorecard))

	// The single-page UI. Registered last so every API route wins the match.
	mux.Handle("GET /", spaHandler())

	s.handler = s.requestLogger(securityHeaders(mux))
	return s
}

// Handler returns the configured root handler.
func (s *Server) Handler() http.Handler { return s.handler }

// securityHeaders applies defence-in-depth headers to every response.
//
// The content security policy is restrictive because it can be: the UI is
// built and embedded, so it loads nothing from a third party at runtime.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; "+
				"font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	info := buildinfo.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"version":  info.Version,
		"revision": info.ShortRevision(),
	})
}

// handleReady reports whether the server can actually serve: liveness without
// a reachable database is a lie that keeps a broken instance in a load
// balancer.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := s.pool.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "unavailable", "detail": "database unreachable",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready"})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.users.List(r.Context())
	if err != nil {
		s.log.Error("listing users", "error", err)
		writeError(w, http.StatusInternalServerError, "could not list users")
		return
	}
	if users == nil {
		users = []authz.Identity{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

// handleAuditList returns the most recent audit rows. Every role may read the
// chain: an audit trail that only the powerful can see is not an audit trail.
func (s *Server) handleAuditList(w http.ResponseWriter, r *http.Request) {
	const limit = 200

	rows, err := s.pool.Query(r.Context(), `
		SELECT seq, occurred_at, actor, action, subject_type, subject_id,
		       coalesce(reason,''), prev_hash, hash,
		       before_state, after_state
		FROM audit_log
		WHERE chain_id = $1
		ORDER BY seq DESC
		LIMIT $2`, audit.GlobalChain, limit)
	if err != nil {
		s.log.Error("reading audit log", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the audit log")
		return
	}
	defer rows.Close()

	type entry struct {
		Seq         int64     `json:"seq"`
		OccurredAt  time.Time `json:"occurred_at"`
		Actor       string    `json:"actor"`
		Action      string    `json:"action"`
		SubjectType string    `json:"subject_type"`
		SubjectID   string    `json:"subject_id"`
		Reason      string    `json:"reason"`
		PrevHash    string    `json:"prev_hash"`
		Hash        string    `json:"hash"`
		Before      any       `json:"before_state"`
		After       any       `json:"after_state"`
	}

	entries := []entry{}
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.Seq, &e.OccurredAt, &e.Actor, &e.Action, &e.SubjectType,
			&e.SubjectID, &e.Reason, &e.PrevHash, &e.Hash, &e.Before, &e.After); err != nil {
			s.log.Error("scanning audit log", "error", err)
			writeError(w, http.StatusInternalServerError, "could not read the audit log")
			return
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		s.log.Error("reading audit log", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read the audit log")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "limit": limit})
}

func (s *Server) handleAuditVerify(w http.ResponseWriter, r *http.Request) {
	res, err := audit.Verify(r.Context(), s.pool, audit.GlobalChain)
	if err != nil {
		s.log.Error("verifying audit chain", "error", err)
		writeError(w, http.StatusInternalServerError, "could not verify the audit chain")
		return
	}
	writeJSON(w, http.StatusOK, res)
}
