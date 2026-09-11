package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"colending/internal/assist"
	"colending/internal/exception"
)

// The AI surface (M12). Every handler here is a read: it takes what the
// deterministic engine already recorded, minimises it, asks the assist
// service, and returns what came back labelled with its source. None of
// them holds a write path — internal/assist cannot even import one — and
// none of them is reachable without PermRead, the same as any other read.

// Option configures a Server beyond its required collaborators.
type Option func(*Server)

// WithAssist attaches the AI assist service and the per-call ceiling.
func WithAssist(svc *assist.Service, timeout time.Duration) Option {
	return func(s *Server) {
		s.ai = svc
		s.aiTimeout = timeout
	}
}

// handleAIStatus tells the UI what it is talking to, so every AI panel can
// show provider and model (brief §6: "surface model name, version, latency,
// and confidence") or the disabled state.
func (s *Server) handleAIStatus(w http.ResponseWriter, _ *http.Request) {
	p := s.ai.Provider()
	st := s.ai.Stats()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":  p.Enabled(),
		"provider": p.Name(),
		"model":    p.Model(),
		"mode":     aiMode(p.Enabled()),
		"stats": map[string]uint64{
			"calls":            st.Calls.Load(),
			"transport_errors": st.TransportErrors.Load(),
			"schema_failures":  st.SchemaFailures.Load(),
			"policy_rejects":   st.PolicyRejects.Load(),
		},
	})
}

func aiMode(enabled bool) string {
	if enabled {
		return "model-assisted"
	}
	return "AI disabled — deterministic mode"
}

// handleExceptionNarrative is job 1: root-cause narration for one exception
// from minimised input.
func (s *Server) handleExceptionNarrative(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	e, err := exception.Get(r.Context(), s.pool, id)
	if errors.Is(err, exception.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such exception")
		return
	}
	if err != nil {
		s.log.Error("reading exception for narration", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read exception")
		return
	}
	now := s.simClock(r)

	ctx, cancel := assist.TimeoutContext(r.Context(), s.aiTimeout)
	defer cancel()
	n := s.ai.Narrate(ctx, minimiseException(e, now))
	if n.Source == assist.SourceFallback {
		s.log.Warn("ai narration fell back", "exception_id", id, "detail", n.Detail)
	}
	writeJSON(w, http.StatusOK, n)
}

// handleExceptionClusters is job 2: themes over the open queue.
func (s *Server) handleExceptionClusters(w http.ResponseWriter, r *http.Request) {
	status := exception.Status(r.URL.Query().Get("status"))
	if status == "" {
		status = exception.StatusOpen
	}
	list, err := exception.List(r.Context(), s.pool, exception.Filter{Status: status})
	if err != nil {
		s.log.Error("listing exceptions for clustering", "error", err)
		writeError(w, http.StatusInternalServerError, "could not list exceptions")
		return
	}
	rows := make([]assist.ExceptionSummary, 0, len(list))
	for _, e := range list {
		rows = append(rows, assist.ExceptionSummary{
			ExceptionID: e.ExceptionID, Classification: string(e.Classification), PartnerCode: e.PartnerCode,
			BusinessDate: e.BusinessDate, AmountINR: e.Amount.String(), CauseConfidence: string(e.CauseConfidence), Cause: e.Cause,
		})
	}

	ctx, cancel := assist.TimeoutContext(r.Context(), s.aiTimeout)
	defer cancel()
	cs := s.ai.Cluster(ctx, rows)
	if cs.Source == assist.SourceFallback && s.ai.Enabled() {
		s.log.Warn("ai clustering fell back", "detail", cs.Detail)
	}
	if cs.Clusters == nil {
		cs.Clusters = []assist.Cluster{}
	}
	writeJSON(w, http.StatusOK, cs)
}

// minimiseException is the one place an exception becomes model input, so
// what a model is allowed to see is reviewable in one function: no raw
// record, no source line, no customer surrogate, no evidence blob (which
// can carry a partner's own reference strings). Member *counts* by type,
// never member ids.
func minimiseException(e exception.Exception, now time.Time) assist.ExceptionInput {
	sources := map[string]bool{}
	for _, m := range e.Members {
		sources[string(m.Type)] = true
	}
	var present []string
	for _, t := range []exception.MemberType{exception.MemberCanonicalEvent, exception.MemberSourceRecord, exception.MemberBatch} {
		if sources[string(t)] {
			present = append(present, string(t))
		}
	}
	age := int(e.Age(now).Hours())
	if age < 0 {
		age = 0
	}
	return assist.ExceptionInput{
		ExceptionID:     e.ExceptionID,
		Classification:  string(e.Classification),
		PartnerCode:     e.PartnerCode,
		AmountINR:       e.Amount.String(),
		BusinessDate:    e.BusinessDate,
		AgeHours:        age,
		Status:          string(e.Status),
		Cause:           e.Cause,
		CauseConfidence: string(e.CauseConfidence),
		NextAction:      e.NextAction,
		Overridable:     e.Overridable,
		SourcesPresent:  present,
		MemberCount:     len(e.Members),
	}
}

// writeAIMetrics appends the assist counters to /metrics.
func (s *Server) writeAIMetrics(w http.ResponseWriter) {
	p := s.ai.Provider()
	st := s.ai.Stats()
	enabled := 0
	if p.Enabled() {
		enabled = 1
	}
	fmt.Fprintf(w, "# HELP colending_ai_enabled Whether a model provider is configured (1) or the process is in deterministic mode (0).\n")
	fmt.Fprintf(w, "# TYPE colending_ai_enabled gauge\n")
	fmt.Fprintf(w, "colending_ai_enabled{provider=%q,model=%q} %d\n\n", p.Name(), p.Model(), enabled)

	fmt.Fprintf(w, "# HELP colending_ai_calls_total Model calls attempted since process start.\n")
	fmt.Fprintf(w, "# TYPE colending_ai_calls_total counter\n")
	fmt.Fprintf(w, "colending_ai_calls_total %d\n\n", st.Calls.Load())

	fmt.Fprintf(w, "# HELP colending_ai_failures_total Model calls that fell back to the deterministic answer, by cause.\n")
	fmt.Fprintf(w, "# TYPE colending_ai_failures_total counter\n")
	fmt.Fprintf(w, "colending_ai_failures_total{kind=\"transport\"} %d\n", st.TransportErrors.Load())
	fmt.Fprintf(w, "colending_ai_failures_total{kind=\"schema\"} %d\n", st.SchemaFailures.Load())
	fmt.Fprintf(w, "colending_ai_failures_total{kind=\"policy\"} %d\n\n", st.PolicyRejects.Load())
}
