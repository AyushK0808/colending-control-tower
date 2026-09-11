package httpapi

import (
	"errors"
	"net/http"

	"colending/internal/config"
	"colending/internal/exception"
	"colending/internal/priority"
)

// The prioritisation and portfolio surface (M13, brief §7). Every handler
// re-reads config/priority.yaml on the request: the model is a file, and a
// weight change must reorder the queue on the next read with no restart —
// that is the exit gate, and caching the config would quietly defeat it.

func (s *Server) loadPriority(w http.ResponseWriter) (priority.Config, exception.ClosePolicy, bool) {
	cfg, err := priority.Load(config.Path(priority.DefaultPath))
	if err != nil {
		s.log.Error("loading priority model", "error", err)
		writeError(w, http.StatusInternalServerError, "priority model is unavailable: "+err.Error())
		return priority.Config{}, exception.ClosePolicy{}, false
	}
	policy, err := exception.LoadClosePolicy(config.Path("config/close-policy.yaml"))
	if err != nil {
		s.log.Error("loading close policy", "error", err)
		writeError(w, http.StatusInternalServerError, "close policy is unavailable")
		return priority.Config{}, exception.ClosePolicy{}, false
	}
	return cfg, policy, true
}

// handleExceptionsRanked serves the queue in priority order with the
// per-factor breakdown on every row, and the model's identity beside it.
func (s *Server) handleExceptionsRanked(w http.ResponseWriter, r *http.Request) {
	cfg, policy, ok := s.loadPriority(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	list, err := exception.ListRanked(r.Context(), s.pool, exception.Filter{
		Status:         exception.Status(q.Get("status")),
		Classification: exception.Classification(q.Get("classification")),
		BusinessDate:   q.Get("business_date"),
	}, cfg, policy, s.simClock(r))
	if err != nil {
		s.log.Error("ranking exceptions", "error", err)
		writeError(w, http.StatusInternalServerError, "could not rank exceptions")
		return
	}
	if list == nil {
		list = []exception.Ranked{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"exceptions": list,
		"model": map[string]any{
			"name": cfg.Name, "config_hash": cfg.Hash, "weights": cfg.Weights, "max_score": cfg.MaxScore(), "factors": priority.Factors,
		},
	})
}

// handleExceptionCompare answers "why is a above b" for any two ids.
func (s *Server) handleExceptionCompare(w http.ResponseWriter, r *http.Request) {
	a, b := r.URL.Query().Get("a"), r.URL.Query().Get("b")
	if a == "" || b == "" || a == b {
		writeError(w, http.StatusBadRequest, "expected ?a=<exception_id>&b=<exception_id>, distinct")
		return
	}
	cfg, policy, ok := s.loadPriority(w)
	if !ok {
		return
	}
	cmp, err := exception.Compare(r.Context(), s.pool, a, b, cfg, policy, s.simClock(r))
	if errors.Is(err, exception.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such exception")
		return
	}
	if err != nil {
		s.log.Error("comparing exceptions", "error", err)
		writeError(w, http.StatusInternalServerError, "could not compare exceptions")
		return
	}
	writeJSON(w, http.StatusOK, cmp)
}

// handlePartnerTrends serves brief §2's partner-management view: which
// partner repeatedly creates exceptions, by class, over business dates.
func (s *Server) handlePartnerTrends(w http.ResponseWriter, r *http.Request) {
	policy, err := exception.LoadClosePolicy(config.Path("config/close-policy.yaml"))
	if err != nil {
		s.log.Error("loading close policy", "error", err)
		writeError(w, http.StatusInternalServerError, "close policy is unavailable")
		return
	}
	trends, err := exception.PartnerTrends(r.Context(), s.pool, policy)
	if err != nil {
		s.log.Error("aggregating partner trends", "error", err)
		writeError(w, http.StatusInternalServerError, "could not aggregate partner trends")
		return
	}
	if trends == nil {
		trends = []exception.PartnerTrend{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"partners": trends})
}
