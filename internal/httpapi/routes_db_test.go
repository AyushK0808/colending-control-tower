package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/authz"
	"colending/internal/config"
	"colending/internal/store"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func jsonBody(t *testing.T, v any) *bytes.Reader {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(body)
}

func testServer(t *testing.T) (*httptest.Server, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()

	env, err := config.Load()
	if err != nil {
		t.Skipf("config.Load: %v", err)
	}
	pool, err := store.Open(ctx, env.DatabaseURL)
	if err != nil {
		t.Skipf("no database reachable, skipping integration test: %v", err)
	}
	if _, err := store.Migrate(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE app_user CASCADE`); err != nil {
		pool.Close()
		t.Fatalf("truncate app_user: %v", err)
	}
	spec, err := authz.LoadUserFile("../../config/users.yaml")
	if err != nil {
		pool.Close()
		t.Fatalf("loading config/users.yaml: %v", err)
	}
	if _, err := authz.Seed(ctx, pool, spec, "test-setup", time.Now().UTC()); err != nil {
		pool.Close()
		t.Fatalf("seeding users: %v", err)
	}

	tokens, err := authz.NewTokenIssuer([]byte("test-secret-at-least-32-bytes-long!!"), time.Hour)
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	log := testLogger()
	srv := New(pool, authz.NewPostgresProvider(pool), tokens, log)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		pool.Close()
	})
	return ts, pool
}

// login returns a cookie jar-free header carrying the session cookie.
func loginCookie(t *testing.T, ts *httptest.Server, userID, password string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/api/auth/login", jsonBody(t, map[string]string{
		"user_id": userID, "password": password,
	}))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login as %s: status %d", userID, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			return c.Name + "=" + c.Value
		}
	}
	t.Fatalf("login as %s: no session cookie set", userID)
	return ""
}

// TestNoRoutePermitsAWriteToFinancialSourceState is the M9 structural exit
// gate: "No UI action may write a financial source event." It is a route
// inventory, not a code comment — every plausible write path into
// source_record or canonical_event.amount is probed directly and must not
// exist on this server at all (404), regardless of role or session.
func TestNoRoutePermitsAWriteToFinancialSourceState(t *testing.T) {
	ts, _ := testServer(t)
	cookie := loginCookie(t, ts, "anita.fin", "approver-demo-2026") // the most privileged role

	forbiddenWritePaths := []struct {
		method, path string
	}{
		{http.MethodPost, "/api/source-records"},
		{http.MethodPut, "/api/source-records/1"},
		{http.MethodPatch, "/api/source-records/1"},
		{http.MethodDelete, "/api/source-records/1"},
		{http.MethodPost, "/api/canonical-events"},
		{http.MethodPut, "/api/canonical-events/abc"},
		{http.MethodPatch, "/api/canonical-events/abc"},
		{http.MethodPost, "/api/canonical-events/abc/amount"},
		{http.MethodPost, "/api/match-groups"},
		{http.MethodPost, "/api/ingest"},
		{http.MethodPost, "/api/reconcile"},
		{http.MethodPost, "/api/canonicalize"},
	}
	for _, p := range forbiddenWritePaths {
		req, err := http.NewRequest(p.method, ts.URL+p.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", cookie)
		if p.method != http.MethodDelete && p.method != http.MethodPut && p.method != http.MethodPatch {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		// Go's http.ServeMux returns 405 rather than 404 when a path matches a
		// registered pattern (here, the SPA's catch-all "GET /") but not the
		// method — either way, nothing under this path accepted the write.
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status %d, want 404 or 405 — this server must expose no write path to financial source state at all",
				p.method, p.path, resp.StatusCode)
		}
	}
}

// TestKnownReadRoutesRespond is the positive half of the route inventory: the
// documented read surface actually exists, so the negative assertion above
// is a real inventory rather than an accidentally-empty route table.
func TestKnownReadRoutesRespond(t *testing.T) {
	ts, _ := testServer(t)
	cookie := loginCookie(t, ts, "sameer.audit", "auditor-demo-2026") // read-only role

	for _, path := range []string{
		"/api/auth/me", "/api/users", "/api/audit", "/api/audit/verify",
		"/api/exceptions", "/api/ledger", "/api/batches",
		"/api/exceptions/ranked", "/api/trends/partners", "/api/ai/status", "/api/exceptions/clusters",
	} {
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", cookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			t.Errorf("GET %s: 404 — expected this route to exist", path)
		}
		if resp.StatusCode >= 500 {
			t.Errorf("GET %s: %d — a read route must not fail on an empty database", path, resp.StatusCode)
		}
	}
}

// TestAIRoutesAnswerDisabledWithNoProvider is M12's first exit gate: with no
// API key and no provider configured, every AI surface still answers, and
// says "AI disabled — deterministic mode" rather than erroring — and
// /metrics reports the counters at zero.
func TestAIRoutesAnswerDisabledWithNoProvider(t *testing.T) {
	ts, _ := testServer(t)
	cookie := loginCookie(t, ts, "sameer.audit", "auditor-demo-2026") // read-only role is enough

	get := func(path string) (int, string) {
		req, err := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", cookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	if code, body := get("/api/ai/status"); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"enabled":false`)) ||
		!bytes.Contains([]byte(body), []byte("AI disabled — deterministic mode")) {
		t.Fatalf("/api/ai/status: %d %s", code, body)
	}
	if code, body := get("/api/exceptions/clusters"); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"source":"disabled"`)) {
		t.Fatalf("/api/exceptions/clusters: %d %s", code, body)
	}
	if code, _ := get("/api/exceptions/does-not-exist/narrative"); code != http.StatusNotFound {
		t.Fatalf("narrative for an unknown exception: %d", code)
	}
	if code, body := get("/metrics"); code != http.StatusOK ||
		!bytes.Contains([]byte(body), []byte(`colending_ai_enabled{provider="null",model=""} 0`)) ||
		!bytes.Contains([]byte(body), []byte(`colending_ai_failures_total{kind="schema"} 0`)) {
		t.Fatalf("/metrics: %d %s", code, body)
	}
}
