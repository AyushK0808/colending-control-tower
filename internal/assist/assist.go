// Package assist is M12: the two AI-assisted jobs brief §6 permits —
// root-cause narration on one exception, and clustering open exceptions
// into themes — built under the brief's constraints, literally:
//
//   - "Use minimised, structured input." A model sees ExceptionInput and
//     ExceptionSummary: classification, partner, an amount as a string, an
//     age, the deterministic engine's own cause and confidence. Never a raw
//     payload, never a source line, never a customer surrogate.
//   - "Validate outputs against a typed schema and deterministic policy
//     gates." Every model reply is parsed into Narrative or ClusterSet,
//     field-checked, length-capped, and passed through policy gates
//     (a narration may not recommend altering a source record; a cluster
//     may not name an exception it was not shown). Anything that fails
//     becomes the deterministic fallback — a string that says so, not a
//     crash, and the failure is counted in Stats for /metrics.
//   - "Keep the deterministic path fully functional without the model."
//     With the null provider every function here still returns a complete,
//     usable value: the fallback narrative is the exception's own recorded
//     cause; the fallback clustering is the same (classification, partner)
//     grouping partner trends are built on.
//
// This package holds no database handle of any kind, and imports nothing
// that does — TestNoDatabaseDependency proves it for both this package and
// internal/llm. Read-only with respect to financial state is structural.
package assist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"colending/internal/llm"
)

// Source says where a result came from, so the UI can label it honestly.
type Source string

const (
	SourceModel    Source = "model"
	SourceFallback Source = "fallback" // the model was asked and its output was rejected or the call failed
	SourceDisabled Source = "disabled" // no model configured: deterministic mode
)

// Stats are process-lifetime counters /metrics exposes. Every failure
// class is counted separately, because "the model was down" and "the model
// answered nonsense" are different operational signals.
type Stats struct {
	Calls           atomic.Uint64
	TransportErrors atomic.Uint64 // the call itself failed: network, HTTP status, timeout
	SchemaFailures  atomic.Uint64 // the reply did not parse into the typed schema
	PolicyRejects   atomic.Uint64 // the reply parsed but a deterministic gate refused it
}

// Service wraps a provider with the counters and a small in-memory cache.
// The cache is keyed by the input's own fingerprint: a narration for an
// exception that has not changed is the same narration, and re-asking a
// hosted model for it on every panel open is both slow and a cost.
type Service struct {
	provider llm.Provider
	stats    Stats

	mu    sync.Mutex
	cache map[string]Narrative
}

// New wraps a provider.
func New(p llm.Provider) *Service {
	if p == nil {
		p = llm.Null{}
	}
	return &Service{provider: p, cache: map[string]Narrative{}}
}

// Provider exposes the backend's identity for disclosure in the UI.
func (s *Service) Provider() llm.Provider { return s.provider }

// Stats exposes the counters for /metrics.
func (s *Service) Stats() *Stats { return &s.stats }

// Enabled reports whether a model may be called at all.
func (s *Service) Enabled() bool { return s.provider.Enabled() }

// ---------------------------------------------------------------------------
// Job 1 — root-cause narration
// ---------------------------------------------------------------------------

// ExceptionInput is the minimised view of one exception a model is shown.
// Every field is either an enum, a number, or text the deterministic engine
// itself wrote. There is no field for a raw record and there will not be.
type ExceptionInput struct {
	ExceptionID     string   `json:"exception_id"`
	Classification  string   `json:"classification"`
	PartnerCode     string   `json:"partner_code"`
	AmountINR       string   `json:"amount_inr"`
	BusinessDate    string   `json:"business_date"`
	AgeHours        int      `json:"age_hours"`
	Status          string   `json:"status"`
	Cause           string   `json:"engine_cause"`
	CauseConfidence string   `json:"engine_cause_confidence"`
	NextAction      string   `json:"engine_next_action"`
	Overridable     bool     `json:"overridable"`
	SourcesPresent  []string `json:"sources_present"`
	MemberCount     int      `json:"member_count"`
	MatchTraceNotes []string `json:"match_trace_notes,omitempty"`
}

// Narrative is the typed output. Nothing in it is ever acted on by code —
// it is displayed beside the deterministic cause, labelled with its source.
type Narrative struct {
	ExceptionID     string  `json:"exception_id"`
	Summary         string  `json:"summary"`
	LikelyCause     string  `json:"likely_cause"`
	SuggestedAction string  `json:"suggested_action"`
	Confidence      float64 `json:"confidence"`

	Source    Source `json:"source"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	LatencyMS int64  `json:"latency_ms"`
	// Detail explains a fallback: what failed, so an operator can tell
	// "model down" from "model answered something the gates refused".
	Detail string `json:"detail,omitempty"`
}

const narrationSystem = `You are assisting an operations analyst reconciling co-lending transactions between an originator, a loan management system, and a bank. You are given one exception as structured JSON. You may NOT invent records, amounts, or identifiers not present in the input, and you may NOT recommend editing, deleting, or altering any source record — source records are immutable evidence. Your job is to explain, in plain language, what most likely went wrong and what a person should check next.

Respond with ONLY a JSON object of this exact shape and nothing else:
{"summary": string (one sentence), "likely_cause": string (one or two sentences), "suggested_action": string (one or two sentences, an investigative step), "confidence": number between 0 and 1}`

// maxFieldLen caps every free-text field. A model that returns an essay is
// a model whose output was not what was asked for.
const maxFieldLen = 600

// Narrate runs job 1. It never returns an error: a caller always gets a
// complete Narrative, labelled with where it came from.
func (s *Service) Narrate(ctx context.Context, in ExceptionInput) Narrative {
	fallback := fallbackNarrative(in)
	if !s.provider.Enabled() {
		fallback.Source = SourceDisabled
		fallback.Detail = llm.ErrDisabled.Error()
		return fallback
	}

	key := fingerprint(in)
	s.mu.Lock()
	if cached, ok := s.cache[key]; ok {
		s.mu.Unlock()
		return cached
	}
	s.mu.Unlock()

	userJSON, _ := json.Marshal(in)
	s.stats.Calls.Add(1)
	resp, err := s.provider.Complete(ctx, llm.Request{System: narrationSystem, User: string(userJSON), MaxTokens: 400})
	fallback.Provider, fallback.Model, fallback.LatencyMS = resp.Provider, resp.Model, resp.Latency.Milliseconds()
	if err != nil {
		s.stats.TransportErrors.Add(1)
		fallback.Detail = "model call failed: " + err.Error()
		return fallback
	}

	var out struct {
		Summary         string  `json:"summary"`
		LikelyCause     string  `json:"likely_cause"`
		SuggestedAction string  `json:"suggested_action"`
		Confidence      float64 `json:"confidence"`
	}
	if err := decodeStrict(resp.Text, &out); err != nil {
		s.stats.SchemaFailures.Add(1)
		fallback.Detail = "model output failed schema validation: " + err.Error()
		return fallback
	}
	if strings.TrimSpace(out.Summary) == "" || strings.TrimSpace(out.LikelyCause) == "" || strings.TrimSpace(out.SuggestedAction) == "" {
		s.stats.SchemaFailures.Add(1)
		fallback.Detail = "model output failed schema validation: a required field is missing"
		return fallback
	}
	n := Narrative{
		ExceptionID: in.ExceptionID,
		Summary:     strings.TrimSpace(out.Summary), LikelyCause: strings.TrimSpace(out.LikelyCause),
		SuggestedAction: strings.TrimSpace(out.SuggestedAction), Confidence: out.Confidence,
		Source: SourceModel, Provider: resp.Provider, Model: resp.Model, LatencyMS: resp.Latency.Milliseconds(),
	}
	if err := gateNarrative(n); err != nil {
		s.stats.PolicyRejects.Add(1)
		fallback.Detail = "model output refused by policy gate: " + err.Error()
		return fallback
	}

	s.mu.Lock()
	s.cache[key] = n
	s.mu.Unlock()
	return n
}

// fallbackNarrative is the deterministic answer: the engine's own recorded
// cause and next action, verbatim, confidence reported as the engine's own
// label rather than a fabricated number.
func fallbackNarrative(in ExceptionInput) Narrative {
	conf := 0.5
	if in.CauseConfidence == "confirmed" {
		conf = 1.0
	}
	return Narrative{
		ExceptionID:     in.ExceptionID,
		Summary:         fmt.Sprintf("%s on %s for INR %s (%s).", in.Classification, in.PartnerCode, in.AmountINR, in.CauseConfidence),
		LikelyCause:     in.Cause,
		SuggestedAction: in.NextAction,
		Confidence:      conf,
		Source:          SourceFallback,
		Provider:        "deterministic",
	}
}

// forbiddenAction refuses any suggestion that a source record be changed.
// Brief §8's source immutability is a gate here, not a hope: even a model
// that has read the system prompt and ignored it cannot get that sentence
// onto an operator's screen.
var forbiddenAction = regexp.MustCompile(`(?i)\b(delete|remove|edit|modify|alter|amend|rewrite|overwrite|correct)\b[^.]{0,40}\b(source|raw|original|bank|originator|lms|ledger)\b[^.]{0,20}\b(record|event|row|file|entry|line|data)`)

func gateNarrative(n Narrative) error {
	if n.Summary == "" || n.LikelyCause == "" || n.SuggestedAction == "" {
		return errors.New("a required field is empty")
	}
	for name, v := range map[string]string{"summary": n.Summary, "likely_cause": n.LikelyCause, "suggested_action": n.SuggestedAction} {
		if len(v) > maxFieldLen {
			return fmt.Errorf("%s exceeds %d characters", name, maxFieldLen)
		}
		if forbiddenAction.MatchString(v) {
			return fmt.Errorf("%s recommends altering a source record", name)
		}
	}
	if n.Confidence < 0 || n.Confidence > 1 {
		return fmt.Errorf("confidence %v is outside [0,1]", n.Confidence)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Job 2 — clustering open exceptions into themes
// ---------------------------------------------------------------------------

// ExceptionSummary is the minimised per-exception row a model is shown for
// clustering: even less than ExceptionInput, because the question is
// "which of these belong together", not "why".
type ExceptionSummary struct {
	ExceptionID     string `json:"exception_id"`
	Classification  string `json:"classification"`
	PartnerCode     string `json:"partner_code"`
	BusinessDate    string `json:"business_date"`
	AmountINR       string `json:"amount_inr"`
	CauseConfidence string `json:"engine_cause_confidence"`
	Cause           string `json:"engine_cause"`
}

// Cluster is one theme.
type Cluster struct {
	Theme        string   `json:"theme"`
	Rationale    string   `json:"rationale"`
	ExceptionIDs []string `json:"exception_ids"`
	// Partner and Classification are populated by the deterministic
	// fallback, where a cluster is exactly one (partner, classification)
	// pair; a model-made cluster may cut across them and leaves these empty.
	Partner        string `json:"partner_code,omitempty"`
	Classification string `json:"classification,omitempty"`
}

// ClusterSet is the typed output of job 2.
type ClusterSet struct {
	Clusters  []Cluster `json:"clusters"`
	Input     int       `json:"input_count"`
	Source    Source    `json:"source"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	LatencyMS int64     `json:"latency_ms"`
	Detail    string    `json:"detail,omitempty"`
}

const clusterSystem = `You are assisting an operations analyst. You are given a JSON array of open reconciliation exceptions, each with an id, a classification, a partner code, a business date, an amount, and the deterministic engine's own cause note. Group them into a small number of themes that would help a person work the queue — for example, one partner repeatedly missing a feed, or a batch of amount mismatches sharing a date. Every exception id in your answer MUST come from the input; do not invent ids; put each id in at most one theme.

Respond with ONLY a JSON object of this exact shape and nothing else:
{"clusters": [{"theme": string (short label), "rationale": string (one sentence), "exception_ids": [string, ...]}, ...]}`

// maxClusterInput bounds how many rows are sent to a model in one call. A
// queue larger than this is clustered deterministically; a hosted model's
// context window is not a place to discover the queue is bigger than it was
// yesterday.
const maxClusterInput = 150

// Cluster runs job 2. Like Narrate it never errors; the fallback is the
// same (partner, classification) grouping brief §7's partner trends use, so
// "AI disabled" still yields a useful, deterministic answer.
func (s *Service) Cluster(ctx context.Context, rows []ExceptionSummary) ClusterSet {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ExceptionID < rows[j].ExceptionID })
	fallback := DeterministicClusters(rows)
	if !s.provider.Enabled() {
		fallback.Source = SourceDisabled
		fallback.Detail = llm.ErrDisabled.Error()
		return fallback
	}
	if len(rows) == 0 {
		fallback.Source = SourceFallback
		fallback.Detail = "nothing to cluster"
		return fallback
	}
	if len(rows) > maxClusterInput {
		fallback.Source = SourceFallback
		fallback.Detail = fmt.Sprintf("%d exceptions exceeds the %d-row model input bound; clustered deterministically", len(rows), maxClusterInput)
		return fallback
	}

	userJSON, _ := json.Marshal(rows)
	s.stats.Calls.Add(1)
	resp, err := s.provider.Complete(ctx, llm.Request{System: clusterSystem, User: string(userJSON), MaxTokens: 1200})
	fallback.Source = SourceFallback
	fallback.Provider, fallback.Model, fallback.LatencyMS = resp.Provider, resp.Model, resp.Latency.Milliseconds()
	if err != nil {
		s.stats.TransportErrors.Add(1)
		fallback.Detail = "model call failed: " + err.Error()
		return fallback
	}

	var out struct {
		Clusters []struct {
			Theme        string   `json:"theme"`
			Rationale    string   `json:"rationale"`
			ExceptionIDs []string `json:"exception_ids"`
		} `json:"clusters"`
	}
	if err := decodeStrict(resp.Text, &out); err != nil {
		s.stats.SchemaFailures.Add(1)
		fallback.Detail = "model output failed schema validation: " + err.Error()
		return fallback
	}

	known := make(map[string]bool, len(rows))
	for _, r := range rows {
		known[r.ExceptionID] = true
	}
	seen := map[string]bool{}
	set := ClusterSet{Input: len(rows), Source: SourceModel, Provider: resp.Provider, Model: resp.Model, LatencyMS: resp.Latency.Milliseconds()}
	for _, c := range out.Clusters {
		theme := strings.TrimSpace(c.Theme)
		if theme == "" || len(theme) > maxFieldLen || len(c.Rationale) > maxFieldLen {
			s.stats.PolicyRejects.Add(1)
			fallback.Detail = "model output refused by policy gate: a theme is empty or over-long"
			return fallback
		}
		if len(c.ExceptionIDs) == 0 {
			continue
		}
		ids := make([]string, 0, len(c.ExceptionIDs))
		for _, id := range c.ExceptionIDs {
			if !known[id] {
				s.stats.PolicyRejects.Add(1)
				fallback.Detail = fmt.Sprintf("model output refused by policy gate: exception %q was not in the input", id)
				return fallback
			}
			if seen[id] {
				s.stats.PolicyRejects.Add(1)
				fallback.Detail = fmt.Sprintf("model output refused by policy gate: exception %q placed in two themes", id)
				return fallback
			}
			seen[id] = true
			ids = append(ids, id)
		}
		sort.Strings(ids)
		set.Clusters = append(set.Clusters, Cluster{Theme: theme, Rationale: strings.TrimSpace(c.Rationale), ExceptionIDs: ids})
	}
	if len(set.Clusters) == 0 {
		s.stats.PolicyRejects.Add(1)
		fallback.Detail = "model output refused by policy gate: no themes"
		return fallback
	}
	// Anything the model left out is still in the queue. It goes into a
	// final, explicitly labelled theme rather than vanishing from the view.
	var rest []string
	for _, r := range rows {
		if !seen[r.ExceptionID] {
			rest = append(rest, r.ExceptionID)
		}
	}
	if len(rest) > 0 {
		set.Clusters = append(set.Clusters, Cluster{Theme: "Unthemed", Rationale: "not placed in a theme by the model; still open", ExceptionIDs: rest})
	}
	return set
}

// DeterministicClusters groups by (partner, classification) — the same
// axis partner trends aggregate on, and the answer the queue gets with no
// model at all.
func DeterministicClusters(rows []ExceptionSummary) ClusterSet {
	type key struct{ partner, class string }
	groups := map[key][]string{}
	for _, r := range rows {
		k := key{r.PartnerCode, r.Classification}
		groups[k] = append(groups[k], r.ExceptionID)
	}
	keys := make([]key, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(groups[keys[i]]) != len(groups[keys[j]]) {
			return len(groups[keys[i]]) > len(groups[keys[j]])
		}
		if keys[i].partner != keys[j].partner {
			return keys[i].partner < keys[j].partner
		}
		return keys[i].class < keys[j].class
	})
	set := ClusterSet{Input: len(rows), Source: SourceFallback, Provider: "deterministic"}
	for _, k := range keys {
		ids := groups[k]
		sort.Strings(ids)
		set.Clusters = append(set.Clusters, Cluster{
			Theme:          fmt.Sprintf("%s · %s", k.partner, k.class),
			Rationale:      fmt.Sprintf("%d open exception(s) of the same classification from the same partner", len(ids)),
			ExceptionIDs:   ids,
			Partner:        k.partner,
			Classification: k.class,
		})
	}
	return set
}

// ---------------------------------------------------------------------------
// shared
// ---------------------------------------------------------------------------

// decodeStrict parses a model reply as one JSON object, tolerating the one
// thing models reliably get wrong — wrapping the object in a code fence —
// and nothing else: unknown fields are an error, and so is trailing text.
func decodeStrict(text string, into any) error {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing content after the JSON object")
	}
	return nil
}

func fingerprint(in ExceptionInput) string {
	b, _ := json.Marshal(in)
	return string(b)
}

// TimeoutContext bounds one model call. Kept here so every caller applies
// the same ceiling and a slow provider degrades to a fallback rather than
// holding a request open.
func TimeoutContext(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		d = 20 * time.Second
	}
	return context.WithTimeout(ctx, d)
}
