package assist

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"colending/internal/llm"
)

// scripted is a Provider that replies with whatever the test says, in
// order, and records what it was shown.
type scripted struct {
	replies []string
	errs    []error
	seen    []llm.Request
}

func (s *scripted) Name() string  { return "scripted" }
func (s *scripted) Model() string { return "scripted-1" }
func (s *scripted) Enabled() bool { return true }
func (s *scripted) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	s.seen = append(s.seen, req)
	i := len(s.seen) - 1
	if i < len(s.errs) && s.errs[i] != nil {
		return llm.Response{Provider: "scripted", Model: "scripted-1"}, s.errs[i]
	}
	reply := ""
	if i < len(s.replies) {
		reply = s.replies[i]
	}
	return llm.Response{Text: reply, Provider: "scripted", Model: "scripted-1", Latency: 7 * time.Millisecond}, nil
}

func sampleInput() ExceptionInput {
	return ExceptionInput{
		ExceptionID: "abc", Classification: "amount_or_allocation_mismatch", PartnerCode: "P001",
		AmountINR: "125000.00", BusinessDate: "2026-09-14", AgeHours: 5, Status: "open",
		Cause: "bank leg differs from instruction by INR 10.00", CauseConfidence: "inferred",
		NextAction: "compare the bank narration against the instruction", SourcesPresent: []string{"originator", "bank"},
		MemberCount: 2,
	}
}

func TestNullProviderRendersDisabledDeterministicMode(t *testing.T) {
	svc := New(llm.Null{})
	n := svc.Narrate(context.Background(), sampleInput())
	if n.Source != SourceDisabled {
		t.Fatalf("source = %s, want disabled", n.Source)
	}
	if !strings.Contains(n.Detail, "AI disabled — deterministic mode") {
		t.Fatalf("detail = %q, want the disabled message", n.Detail)
	}
	if n.LikelyCause != sampleInput().Cause || n.SuggestedAction != sampleInput().NextAction {
		t.Fatalf("fallback must carry the engine's own cause and next action verbatim: %+v", n)
	}
	if svc.Stats().Calls.Load() != 0 {
		t.Fatalf("null provider must never be called")
	}

	cs := svc.Cluster(context.Background(), []ExceptionSummary{
		{ExceptionID: "a", PartnerCode: "P001", Classification: "x"},
		{ExceptionID: "b", PartnerCode: "P001", Classification: "x"},
		{ExceptionID: "c", PartnerCode: "P002", Classification: "y"},
	})
	if cs.Source != SourceDisabled || len(cs.Clusters) != 2 {
		t.Fatalf("disabled clustering must still group deterministically: %+v", cs)
	}
	if cs.Clusters[0].Partner != "P001" || len(cs.Clusters[0].ExceptionIDs) != 2 {
		t.Fatalf("largest group first: %+v", cs.Clusters[0])
	}
}

func TestMalformedModelOutputFallsBackAndIsCounted(t *testing.T) {
	cases := map[string]string{
		"not json":         "Sure! Here's my analysis: the bank leg is wrong.",
		"unknown field":    `{"summary":"s","likely_cause":"c","suggested_action":"a","confidence":0.5,"extra":1}`,
		"missing field":    `{"summary":"s","confidence":0.5}`,
		"trailing content": `{"summary":"s","likely_cause":"c","suggested_action":"a","confidence":0.5} and also…`,
		"empty":            ``,
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			p := &scripted{replies: []string{reply}}
			svc := New(p)
			n := svc.Narrate(context.Background(), sampleInput())
			if n.Source != SourceFallback {
				t.Fatalf("source = %s, want fallback", n.Source)
			}
			if svc.Stats().SchemaFailures.Load() != 1 {
				t.Fatalf("schema failure not counted: %+v", svc.Stats())
			}
			if n.LikelyCause != sampleInput().Cause {
				t.Fatalf("fallback must be the deterministic cause, got %q", n.LikelyCause)
			}
			if n.Model != "scripted-1" || n.Provider != "scripted" {
				t.Fatalf("provenance must survive a fallback: %+v", n)
			}
		})
	}
}

func TestTransportFailureFallsBackAndIsCounted(t *testing.T) {
	p := &scripted{errs: []error{errors.New("connection refused")}}
	svc := New(p)
	n := svc.Narrate(context.Background(), sampleInput())
	if n.Source != SourceFallback || svc.Stats().TransportErrors.Load() != 1 {
		t.Fatalf("transport failure: %+v stats=%+v", n, svc.Stats())
	}
	if !strings.Contains(n.Detail, "connection refused") {
		t.Fatalf("detail should say why: %q", n.Detail)
	}
}

func TestPolicyGateRefusesSourceMutationAdvice(t *testing.T) {
	bad := []string{
		"Delete the bank record and re-run the batch.",
		"You should edit the source record's amount to match.",
		"Modify the originator event so the totals agree.",
	}
	for _, action := range bad {
		reply, _ := json.Marshal(map[string]any{
			"summary": "s", "likely_cause": "c", "suggested_action": action, "confidence": 0.9,
		})
		p := &scripted{replies: []string{string(reply)}}
		svc := New(p)
		n := svc.Narrate(context.Background(), sampleInput())
		if n.Source != SourceFallback {
			t.Fatalf("%q should have been refused, got source=%s", action, n.Source)
		}
		if svc.Stats().PolicyRejects.Load() != 1 {
			t.Fatalf("policy reject not counted for %q", action)
		}
		if !strings.Contains(n.Detail, "altering a source record") {
			t.Fatalf("detail = %q", n.Detail)
		}
	}

	// Confidence outside [0,1] is a gate too.
	reply := `{"summary":"s","likely_cause":"c","suggested_action":"check the narration","confidence":1.7}`
	svc := New(&scripted{replies: []string{reply}})
	if n := svc.Narrate(context.Background(), sampleInput()); n.Source != SourceFallback {
		t.Fatalf("confidence 1.7 should be refused")
	}
}

func TestValidModelOutputIsAcceptedAndCached(t *testing.T) {
	reply := "```json\n" + `{"summary":"The bank settled INR 10 short.","likely_cause":"A fee was netted at the bank.","suggested_action":"Check the bank narration for a fee line.","confidence":0.8}` + "\n```"
	p := &scripted{replies: []string{reply, reply}}
	svc := New(p)

	n := svc.Narrate(context.Background(), sampleInput())
	if n.Source != SourceModel || n.Confidence != 0.8 || n.LatencyMS != 7 {
		t.Fatalf("valid output not accepted: %+v", n)
	}
	// The model must never have seen anything but the minimised input.
	if !strings.Contains(p.seen[0].User, `"amount_inr":"125000.00"`) || strings.Contains(p.seen[0].User, "raw") {
		t.Fatalf("model input was not the minimised struct: %s", p.seen[0].User)
	}

	svc.Narrate(context.Background(), sampleInput())
	if len(p.seen) != 1 {
		t.Fatalf("an unchanged exception must be served from cache, model called %d times", len(p.seen))
	}
	in := sampleInput()
	in.Status = "owned"
	svc.Narrate(context.Background(), in)
	if len(p.seen) != 2 {
		t.Fatalf("a changed exception must be re-narrated")
	}
}

func TestClusterGatesRefuseInventedOrDuplicatedIDs(t *testing.T) {
	rows := []ExceptionSummary{
		{ExceptionID: "a", PartnerCode: "P001", Classification: "x"},
		{ExceptionID: "b", PartnerCode: "P001", Classification: "x"},
		{ExceptionID: "c", PartnerCode: "P002", Classification: "y"},
	}
	cases := map[string]string{
		"invented id":   `{"clusters":[{"theme":"t","rationale":"r","exception_ids":["a","zzz"]}]}`,
		"duplicated id": `{"clusters":[{"theme":"t","rationale":"r","exception_ids":["a","b"]},{"theme":"u","rationale":"r","exception_ids":["b"]}]}`,
		"empty theme":   `{"clusters":[{"theme":"","rationale":"r","exception_ids":["a"]}]}`,
		"no clusters":   `{"clusters":[]}`,
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			svc := New(&scripted{replies: []string{reply}})
			cs := svc.Cluster(context.Background(), rows)
			if cs.Source != SourceFallback {
				t.Fatalf("source = %s, want fallback (%s)", cs.Source, cs.Detail)
			}
			if svc.Stats().PolicyRejects.Load() != 1 {
				t.Fatalf("policy reject not counted")
			}
			if len(cs.Clusters) != 2 {
				t.Fatalf("fallback must be the deterministic grouping, got %d clusters", len(cs.Clusters))
			}
		})
	}

	// A valid answer that omits an id still shows that id, under "Unthemed".
	svc := New(&scripted{replies: []string{`{"clusters":[{"theme":"P001 pair","rationale":"same partner","exception_ids":["b","a"]}]}`}})
	cs := svc.Cluster(context.Background(), rows)
	if cs.Source != SourceModel || len(cs.Clusters) != 2 || cs.Clusters[1].Theme != "Unthemed" || cs.Clusters[1].ExceptionIDs[0] != "c" {
		t.Fatalf("omitted ids must surface as Unthemed: %+v", cs)
	}
	if cs.Clusters[0].ExceptionIDs[0] != "a" {
		t.Fatalf("ids within a cluster must be sorted for determinism: %+v", cs.Clusters[0])
	}
}

func TestOpenAICompatibleClientAgainstFakeServer(t *testing.T) {
	var gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"summary\":\"s\",\"likely_cause\":\"c\",\"suggested_action\":\"look at the fee line\",\"confidence\":0.6}"}}]}`))
	}))
	defer srv.Close()

	p := llm.NewOpenAICompatible("groq", "test-model", srv.URL, "sk-test", srv.Client())
	svc := New(p)
	n := svc.Narrate(context.Background(), sampleInput())
	if n.Source != SourceModel || n.Model != "test-model" || n.Provider != "groq" {
		t.Fatalf("%+v", n)
	}
	if gotAuth != "Bearer sk-test" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if !strings.Contains(gotBody, `"temperature":0`) || !strings.Contains(gotBody, `"json_object"`) {
		t.Fatalf("request body = %s", gotBody)
	}

	// An HTTP error is a transport failure, not a crash.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer bad.Close()
	svc2 := New(llm.NewOpenAICompatible("openrouter", "m", bad.URL, "k", bad.Client()))
	n2 := svc2.Narrate(context.Background(), sampleInput())
	if n2.Source != SourceFallback || svc2.Stats().TransportErrors.Load() != 1 || !strings.Contains(n2.Detail, "429") {
		t.Fatalf("%+v", n2)
	}
}

// TestNoDatabaseDependency is the structural guarantee behind "the AI
// packages hold no database write handle": neither internal/llm nor
// internal/assist may depend, directly or transitively, on the Postgres
// driver or on any package in this module that owns a write path. It asks
// the Go toolchain for the real dependency graph rather than trusting a
// grep of import lines, so an indirect import through a helper package is
// caught the same as a direct one.
func TestNoDatabaseDependency(t *testing.T) {
	forbidden := []string{
		"github.com/jackc/pgx",
		"colending/internal/store",
		"colending/internal/audit",
		"colending/internal/exception",
		"colending/internal/match",
		"colending/internal/ingest",
		"colending/internal/canonical",
		"colending/internal/ruleset",
		"database/sql",
	}
	for _, pkg := range []string{"colending/internal/llm", "colending/internal/assist"} {
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		if err != nil {
			t.Fatalf("go list -deps %s: %v", pkg, err)
		}
		for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			for _, f := range forbidden {
				if strings.HasPrefix(dep, f) {
					t.Errorf("%s depends on %s — the AI packages must have no path to a database write", pkg, dep)
				}
			}
		}
	}
}
