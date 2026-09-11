package assist

import (
	"context"
	"testing"

	"colending/internal/config"
	"colending/internal/llm"
)

// TestLiveProviderFromEnv exercises whatever AI_PROVIDER selects — skipped
// under the default null provider, so the suite never depends on a model
// being reachable. Run it deliberately:
//
//	AI_PROVIDER=ollama go test -run TestLiveProviderFromEnv -v ./internal/assist
//
// It asserts only what can be asserted of a real model: that the pipeline
// ends in a complete Narrative labelled with its true source, and never in
// an error or a panic. Whether the model's answer was accepted or gated is
// reported, not required.
func TestLiveProviderFromEnv(t *testing.T) {
	env, err := config.Load()
	if err != nil || !env.AIEnabled() {
		t.Skip("AI_PROVIDER is null; set AI_PROVIDER=ollama (or a hosted provider with AI_API_KEY) to run")
	}
	svc := New(llm.FromEnv(env))
	ctx, cancel := TimeoutContext(context.Background(), env.AITimeout)
	defer cancel()

	n := svc.Narrate(ctx, sampleInput())
	t.Logf("narrative source=%s provider=%s model=%s latency=%dms detail=%q", n.Source, n.Provider, n.Model, n.LatencyMS, n.Detail)
	t.Logf("  summary: %s\n  likely_cause: %s\n  suggested_action: %s\n  confidence: %.2f", n.Summary, n.LikelyCause, n.SuggestedAction, n.Confidence)
	if n.Source == SourceDisabled || n.Summary == "" || n.LikelyCause == "" || n.SuggestedAction == "" {
		t.Fatalf("live narration did not produce a complete result: %+v", n)
	}

	cs := svc.Cluster(ctx, []ExceptionSummary{
		{ExceptionID: "ex-a1", Classification: "missing_or_malformed_partner_event", PartnerCode: "P002", BusinessDate: "2026-09-14", AmountINR: "80000.00", CauseConfidence: "inferred", Cause: "no bank leg by cut-off plus grace"},
		{ExceptionID: "ex-a2", Classification: "missing_or_malformed_partner_event", PartnerCode: "P002", BusinessDate: "2026-09-14", AmountINR: "120000.00", CauseConfidence: "inferred", Cause: "no bank leg by cut-off plus grace"},
		{ExceptionID: "ex-b1", Classification: "amount_or_allocation_mismatch", PartnerCode: "P001", BusinessDate: "2026-09-14", AmountINR: "10.00", CauseConfidence: "inferred", Cause: "bank leg short by INR 10.00"},
		{ExceptionID: "ex-c1", Classification: "control_total_mismatch", PartnerCode: "P001", BusinessDate: "2026-09-15", AmountINR: "500.00", CauseConfidence: "confirmed", Cause: "declared total differs from computed"},
	})
	t.Logf("clusters source=%s latency=%dms detail=%q", cs.Source, cs.LatencyMS, cs.Detail)
	for _, c := range cs.Clusters {
		t.Logf("  %s (%d): %s — %v", c.Theme, len(c.ExceptionIDs), c.Rationale, c.ExceptionIDs)
	}
	if len(cs.Clusters) == 0 {
		t.Fatalf("live clustering produced nothing, not even the fallback")
	}
	st := svc.Stats()
	t.Logf("stats: calls=%d transport=%d schema=%d policy=%d", st.Calls.Load(), st.TransportErrors.Load(), st.SchemaFailures.Load(), st.PolicyRejects.Load())
}
