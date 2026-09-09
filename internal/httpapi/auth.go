package httpapi

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"colending/internal/audit"
	"colending/internal/authz"
)

type loginRequest struct {
	UserID   string `json:"user_id"`
	Password string `json:"password"`
}

type sessionResponse struct {
	User      authz.Identity `json:"user"`
	ExpiresAt time.Time      `json:"expires_at"`
	// Can lets the UI render the affordances a role actually holds rather than
	// showing a button the server will refuse. The server remains the authority;
	// this is presentation.
	Can map[authz.Permission]bool `json:"can"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "expected {\"user_id\":…,\"password\":…}")
		return
	}
	req.UserID = strings.TrimSpace(req.UserID)
	if req.UserID == "" || req.Password == "" {
		writeError(w, http.StatusBadRequest, "user_id and password are required")
		return
	}

	// Authentication is a wall-clock event. It is not a financial outcome, so
	// it does not read the simulated clock — financial transitions do.
	now := time.Now().UTC()
	client := clientIP(r)

	if retryAfter, blocked := s.throttle.blocked(req.UserID, client, now); blocked {
		s.log.Warn("login throttled", "user_id", req.UserID, "ip", client,
			"retry_after_seconds", int(retryAfter.Seconds()))
		w.Header().Set("Retry-After", itoa(int(retryAfter.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "too many failed attempts; try again shortly")
		return
	}

	id, err := s.users.Authenticate(r.Context(), req.UserID, req.Password)
	if err != nil {
		if !errors.Is(err, authz.ErrInvalidCredentials) {
			s.log.Error("authenticating", "error", err)
			writeError(w, http.StatusInternalServerError, "authentication is unavailable")
			return
		}
		s.throttle.fail(req.UserID, client, now)

		// A refused attempt is evidence. It is recorded with the submitted
		// identifier marked unverified, because at this point no identity has
		// been established.
		s.audit(r, audit.Entry{
			OccurredAt:  now,
			Actor:       "anonymous",
			Action:      "auth.login.refused",
			SubjectType: "session",
			SubjectID:   req.UserID,
			After: map[string]any{
				"submitted_user_id": req.UserID,
				"client_ip":         client,
				"outcome":           "invalid_credentials",
			},
			Reason: "credentials did not verify",
		})
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}

	s.throttle.succeed(req.UserID, client)

	token, expires, err := s.tokens.Issue(id, now)
	if err != nil {
		s.log.Error("issuing session", "error", err)
		writeError(w, http.StatusInternalServerError, "could not start a session")
		return
	}

	s.audit(r, audit.Entry{
		OccurredAt:  now,
		Actor:       id.UserID,
		Action:      "auth.login.succeeded",
		SubjectType: "session",
		SubjectID:   id.UserID,
		After: map[string]any{
			"role":       id.Role.String(),
			"client_ip":  client,
			"expires_at": expires.Format(time.RFC3339),
		},
	})

	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
	s.log.Info("login", "user_id", id.UserID, "role", id.Role, "ip", client)
	writeJSON(w, http.StatusOK, sessionResponse{User: id, ExpiresAt: expires, Can: permissions(id)})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	id, _ := identityFrom(r.Context())
	s.clearSession(w, r)

	s.audit(r, audit.Entry{
		OccurredAt:  time.Now().UTC(),
		Actor:       id.UserID,
		Action:      "auth.logout",
		SubjectType: "session",
		SubjectID:   id.UserID,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "signed out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFrom(r.Context())
	writeJSON(w, http.StatusOK, sessionResponse{
		User:      sess.identity,
		ExpiresAt: sess.expires,
		Can:       permissions(sess.identity),
	})
}

func (s *Server) clearSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   r.TLS != nil,
		SameSite: http.SameSiteStrictMode,
	})
}

// audit records an entry, logging rather than failing the request if the write
// fails. A user must not be locked out because the audit log is unavailable —
// but the gap must be loud, because an unrecorded decision is the thing this
// system exists to prevent.
func (s *Server) audit(r *http.Request, e audit.Entry) {
	if _, err := audit.AppendTx(r.Context(), s.pool, audit.GlobalChain, e); err != nil {
		s.log.Error("AUDIT WRITE FAILED", "action", e.Action, "actor", e.Actor, "error", err)
	}
}

func permissions(id authz.Identity) map[authz.Permission]bool {
	all := []authz.Permission{authz.PermRead, authz.PermAct, authz.PermApprove, authz.PermClose}
	out := make(map[authz.Permission]bool, len(all))
	for _, p := range all {
		out[p] = id.Can(p)
	}
	return out
}

func clientIP(r *http.Request) string {
	// No proxy is assumed. X-Forwarded-For is deliberately ignored: it is
	// client-controlled, and trusting it here would let an attacker evade the
	// login throttle by varying a header.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func itoa(n int) string {
	if n <= 0 {
		return "1"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ---------------------------------------------------------------------------
// Login throttle
// ---------------------------------------------------------------------------

const (
	throttleMaxFailures = 5
	throttleWindow      = 15 * time.Minute
	throttleLockout     = 2 * time.Minute
)

// loginThrottle slows credential stuffing, and bounds how fast a caller can
// grow the audit log with refused attempts.
//
// It is in-process, which is the right scope for a single-binary deployment and
// the wrong scope for several. The Phase 2 design note carries the shared-state
// version.
type loginThrottle struct {
	mu       sync.Mutex
	failures map[string]*failureState
}

type failureState struct {
	count     int
	firstSeen time.Time
	until     time.Time
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{failures: map[string]*failureState{}}
}

func throttleKey(userID, ip string) string { return userID + "\x00" + ip }

func (t *loginThrottle) blocked(userID, ip string, now time.Time) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	st, ok := t.failures[throttleKey(userID, ip)]
	if !ok {
		return 0, false
	}
	if now.Before(st.until) {
		return st.until.Sub(now), true
	}
	return 0, false
}

func (t *loginThrottle) fail(userID, ip string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()

	key := throttleKey(userID, ip)
	st, ok := t.failures[key]
	if !ok || now.Sub(st.firstSeen) > throttleWindow {
		t.failures[key] = &failureState{count: 1, firstSeen: now}
		return
	}
	st.count++
	if st.count >= throttleMaxFailures {
		st.until = now.Add(throttleLockout)
		st.count, st.firstSeen = 0, now
	}
}

func (t *loginThrottle) succeed(userID, ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.failures, throttleKey(userID, ip))
}
