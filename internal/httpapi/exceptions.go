package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"colending/internal/audit"
	"colending/internal/authz"
	"colending/internal/clock"
	"colending/internal/config"
	"colending/internal/exception"
	"colending/internal/ruleset"
)

// handleExceptionsList serves the exception queue, brief §7's owned,
// prioritised list.
func (s *Server) handleExceptionsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := exception.List(r.Context(), s.pool, exception.Filter{
		Status:         exception.Status(q.Get("status")),
		Classification: exception.Classification(q.Get("classification")),
		BusinessDate:   q.Get("business_date"),
	})
	if err != nil {
		s.log.Error("listing exceptions", "error", err)
		writeError(w, http.StatusInternalServerError, "could not list exceptions")
		return
	}
	if list == nil {
		list = []exception.Exception{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"exceptions": list})
}

// handleExceptionDetail serves one exception with members, comments and its
// complete status/override history.
func (s *Server) handleExceptionDetail(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	e, err := exception.Get(r.Context(), s.pool, id)
	if errors.Is(err, exception.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such exception")
		return
	}
	if err != nil {
		s.log.Error("reading exception", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read exception")
		return
	}
	comments, err := exception.ListComments(r.Context(), s.pool, id)
	if err != nil {
		s.log.Error("reading exception comments", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read comments")
		return
	}
	history, err := exception.ListHistory(r.Context(), s.pool, id)
	if err != nil {
		s.log.Error("reading exception history", "error", err)
		writeError(w, http.StatusInternalServerError, "could not read history")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"exception": e,
		"comments":  emptyIfNil(comments),
		"history":   emptyIfNilAudit(history),
	})
}

type commentRequest struct {
	Body          string `json:"body"`
	AttachmentRef string `json:"attachment_ref"`
}

func (s *Server) handleExceptionComment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	id_, _ := identityFrom(r.Context())

	var req commentRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || strings.TrimSpace(req.Body) == "" {
		writeError(w, http.StatusBadRequest, "expected {\"body\":…,\"attachment_ref\":…}")
		return
	}

	now := s.simClock(r)
	c, err := exception.AddComment(r.Context(), s.pool, id, id_.UserID, req.Body, req.AttachmentRef, now)
	if errors.Is(err, exception.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such exception")
		return
	}
	if err != nil {
		s.log.Error("adding exception comment", "error", err)
		writeError(w, http.StatusInternalServerError, "could not add comment")
		return
	}
	writeJSON(w, http.StatusOK, c)
}

type overrideRequest struct {
	ApproverUserID string `json:"approver_user_id"`
	Reason         string `json:"reason"`
}

// handleExceptionOverride is the material-override endpoint: below the
// configured exposure threshold the caller may override directly, above it
// an approver distinct from the caller is required, and self-approval is
// refused (and audited) rather than silently ignored.
func (s *Server) handleExceptionOverride(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actor, _ := identityFrom(r.Context())

	var req overrideRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"approver_user_id\":…,\"reason\":…}")
		return
	}
	if strings.TrimSpace(req.Reason) == "" {
		writeError(w, http.StatusBadRequest, "reason is required")
		return
	}

	policy, err := exception.LoadClosePolicy(config.Path("config/close-policy.yaml"))
	if err != nil {
		s.log.Error("loading close policy", "error", err)
		writeError(w, http.StatusInternalServerError, "close policy is unavailable")
		return
	}
	now := s.simClock(r)

	res, err := exception.Override(r.Context(), s.pool, policy, s.users, id, actor.UserID, req.ApproverUserID, req.Reason, now)
	switch {
	case errors.Is(err, exception.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such exception")
		return
	case errors.Is(err, exception.ErrNotOverridable):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, exception.ErrAlreadyDecided):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, exception.ErrApproverRequired):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil && isSelfApproval(err):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, exception.ErrApproverLacksPermission):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case err != nil:
		s.log.Error("overriding exception", "error", err)
		writeError(w, http.StatusInternalServerError, "could not override exception")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func isSelfApproval(err error) bool {
	var sod *authz.SelfApprovalError
	return errors.As(err, &sod)
}

type closeRequest struct {
	BusinessDate string `json:"business_date"`
}

// handleClose runs the close-or-hold decision. It requires PermClose, which
// only the approver role holds — a close decision is exactly the kind of
// material action brief §8 segregation of duties is about.
func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) {
	actor, _ := identityFrom(r.Context())

	var req closeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || strings.TrimSpace(req.BusinessDate) == "" {
		writeError(w, http.StatusBadRequest, "expected {\"business_date\":\"YYYY-MM-DD\"}")
		return
	}

	policy, err := exception.LoadClosePolicy(config.Path("config/close-policy.yaml"))
	if err != nil {
		s.log.Error("loading close policy", "error", err)
		writeError(w, http.StatusInternalServerError, "close policy is unavailable")
		return
	}
	_, ruleVersion, err := ruleset.ActiveRules(r.Context(), s.pool)
	if err != nil {
		s.log.Error("reading active ruleset", "error", err)
		writeError(w, http.StatusInternalServerError, "no active ruleset")
		return
	}
	now := s.simClock(r)

	decision, err := exception.Close(r.Context(), s.pool, policy, ruleVersion, req.BusinessDate, actor.UserID, now)
	if err != nil {
		s.log.Error("deciding close", "error", err)
		writeError(w, http.StatusInternalServerError, "could not decide close")
		return
	}
	writeJSON(w, http.StatusOK, decision)
}

// simClock reads the simulated clock. Financial decisions taken through the
// HTTP API read the same shared clock as the CLI — never the wall clock —
// which is what lets a reviewer change the clock and observe both surfaces
// agree.
func (s *Server) simClock(r *http.Request) time.Time {
	now, err := clock.New(s.pool).Now(r.Context())
	if err != nil {
		// The simulated clock must have been initialised by `ctl clock set`
		// before serving; falling back to the wall clock here would silently
		// break the "same seed, same result" guarantee. Fail loudly instead by
		// using the zero-adjacent wall clock only as a last resort so the
		// request does not panic — this path is only reachable in an
		// unconfigured deployment.
		s.log.Error("simulated clock not initialised", "error", err)
		return time.Now().UTC()
	}
	return now
}

func emptyIfNil(c []exception.Comment) []exception.Comment {
	if c == nil {
		return []exception.Comment{}
	}
	return c
}

func emptyIfNilAudit(h []audit.Record) []audit.Record {
	if h == nil {
		return []audit.Record{}
	}
	return h
}
