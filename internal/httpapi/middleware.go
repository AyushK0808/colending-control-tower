// Package httpapi serves the JSON API and the embedded single-page UI.
//
// Authorisation is applied at the router, not inside handlers, so that the set
// of routes and the permission each demands can be read in one place — and so
// that adding a route without a permission is a visible omission rather than a
// silent hole.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"colending/internal/authz"
)

type ctxKey int

const identityKey ctxKey = iota

// sessionCookie carries the signed session token.
//
// The token lives in an HttpOnly cookie rather than in localStorage: script on
// the page cannot read it, which removes the most common path from a UI
// scripting bug to a stolen session. SameSite=Strict means the browser will not
// attach it to a cross-site request, which is what defends the state-changing
// endpoints against CSRF.
const sessionCookie = "colending_session"

// session is the authenticated context attached to a request.
type session struct {
	identity authz.Identity
	expires  time.Time
}

// sessionFrom returns the authenticated session attached to the request.
func sessionFrom(ctx context.Context) (session, bool) {
	s, ok := ctx.Value(identityKey).(session)
	return s, ok
}

// identityFrom returns the authenticated identity attached to the request.
func identityFrom(ctx context.Context) (authz.Identity, bool) {
	s, ok := sessionFrom(ctx)
	return s.identity, ok
}

// requireAuth rejects unauthenticated requests and attaches the identity.
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || cookie.Value == "" {
			writeError(w, http.StatusUnauthorized, "not signed in")
			return
		}
		id, expires, err := s.tokens.Verify(cookie.Value)
		if err != nil {
			// Clear the bad cookie so the client stops presenting it.
			s.clearSession(w, r)
			writeError(w, http.StatusUnauthorized, "session expired or invalid")
			return
		}
		ctx := context.WithValue(r.Context(), identityKey, session{identity: id, expires: expires})
		next(w, r.WithContext(ctx))
	}
}

// requirePermission rejects an authenticated request whose role lacks the
// permission. The refusal is logged with the actor, the route, and the missing
// permission, so a denied action leaves evidence.
func (s *Server) requirePermission(p authz.Permission, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		id, _ := identityFrom(r.Context())
		if !id.Can(p) {
			s.log.Warn("authorisation refused",
				"actor", id.UserID, "role", id.Role,
				"permission", p, "method", r.Method, "path", r.URL.Path)
			writeError(w, http.StatusForbidden,
				"role "+id.Role.String()+" does not hold the "+string(p)+" permission")
			return
		}
		next(w, r)
	})
}

// requireJSON rejects a state-changing request that is not a JSON submission.
//
// A browser can be induced to issue a cross-site form POST, but not one
// carrying Content-Type: application/json. Combined with the SameSite=Strict
// session cookie, this is the CSRF defence.
func requireJSON(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ct := r.Header.Get("Content-Type")
		if i := strings.IndexByte(ct, ';'); i >= 0 {
			ct = ct[:i]
		}
		if strings.TrimSpace(ct) != "application/json" {
			writeError(w, http.StatusUnsupportedMediaType, "expected Content-Type: application/json")
			return
		}
		next(w, r)
	}
}

// requestLogger records method, path, status and duration for every request.
func (s *Server) requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)

		s.counters.total.Add(1)
		if rec.status >= 500 {
			s.counters.errors.Add(1)
		}

		level := slog.LevelInfo
		if rec.status >= 500 {
			level = slog.LevelError
		} else if rec.status >= 400 {
			level = slog.LevelWarn
		}
		// Static asset noise is not worth a line each.
		if level == slog.LevelInfo && !strings.HasPrefix(r.URL.Path, "/api/") {
			return
		}
		s.log.Log(r.Context(), level, "http",
			"method", r.Method, "path", r.URL.Path, "status", rec.status)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
		r.ResponseWriter.WriteHeader(code)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil && !errors.Is(err, http.ErrHandlerTimeout) {
		// The status line is already sent; there is nothing useful left to say
		// to the client.
		return
	}
}

type errorBody struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}
