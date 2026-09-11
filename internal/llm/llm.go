// Package llm is the one boundary through which a language model can be
// asked anything — brief §6's "probabilistic or AI-assisted logic" and
// delta D12's LLMProvider interface.
//
// It is deliberately small and deliberately blind. A Provider takes text and
// returns text; it has no idea what an exception, a match or a rupee is.
// Everything that decides what a model may see (minimised, structured input
// — never a raw payload) and what may be done with what comes back (typed
// schema, deterministic policy gates, fallback strings) lives in
// internal/assist, which is the only caller.
//
// Neither this package nor internal/assist imports anything that can write
// to the database — not pgx, not internal/store, not internal/audit. That is
// checked by a test (internal/assist's TestNoDatabaseDependency), so the
// brief's "AI never alters or invents a financial source event" is a
// property the build enforces, not a policy the code is asked to remember.
//
// The default provider is null: no model call is ever attempted, and the
// entire core works that way. The test suite runs that way.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"colending/internal/config"
)

// ErrDisabled is returned by the null provider on every call: AI assistance
// is off and the caller should render its deterministic fallback.
var ErrDisabled = errors.New("llm: AI disabled — deterministic mode")

// Request is one completion request. System frames the task and the output
// schema; User carries the minimised, structured input.
type Request struct {
	System    string
	User      string
	MaxTokens int
}

// Response is what came back, with the provenance brief §6 asks to surface:
// which provider, which model, how long it took.
type Response struct {
	Text     string
	Provider string
	Model    string
	Latency  time.Duration
}

// Provider is the seam a model backend attaches at.
type Provider interface {
	// Name is the provider identifier: null, ollama, openrouter, groq.
	Name() string
	// Model is the model identifier that will be called, for disclosure.
	Model() string
	// Enabled reports whether Complete may ever succeed. The null provider
	// returns false; callers use it to render the disabled state up front.
	Enabled() bool
	Complete(ctx context.Context, req Request) (Response, error)
}

// Null is the default provider: it never calls anything.
type Null struct{}

func (Null) Name() string  { return string(config.AIProviderNull) }
func (Null) Model() string { return "" }
func (Null) Enabled() bool { return false }
func (Null) Complete(context.Context, Request) (Response, error) {
	return Response{Provider: "null"}, ErrDisabled
}

// Default model per provider when AI_MODEL is unset. Chosen for being
// cheap or free and for following a JSON-only instruction reliably; every
// one is overridable through AI_MODEL, and AI-DISCLOSURE.md names what was
// actually used.
var defaultModels = map[config.AIProvider]string{
	config.AIProviderOllama:     "llama3.2",
	config.AIProviderOpenRouter: "meta-llama/llama-3.3-70b-instruct:free",
	config.AIProviderGroq:       "llama-3.3-70b-versatile",
}

var defaultBaseURLs = map[config.AIProvider]string{
	config.AIProviderOllama:     "http://localhost:11434/v1",
	config.AIProviderOpenRouter: "https://openrouter.ai/api/v1",
	config.AIProviderGroq:       "https://api.groq.com/openai/v1",
}

// FromEnv builds the provider the environment selects. AI_PROVIDER is
// infrastructure, not a rule: it can change which model narrates an
// exception, and it can never change a rupee.
func FromEnv(env config.Env) Provider {
	if !env.AIEnabled() {
		return Null{}
	}
	model := env.AIModel
	if model == "" {
		model = defaultModels[env.AIProvider]
	}
	base := env.AIBaseURL
	if base == "" {
		base = defaultBaseURLs[env.AIProvider]
	}
	timeout := env.AITimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &OpenAICompatible{
		name:    string(env.AIProvider),
		model:   model,
		baseURL: strings.TrimRight(base, "/"),
		apiKey:  env.AIAPIKey,
		client:  &http.Client{Timeout: timeout},
	}
}

// OpenAICompatible speaks the chat-completions dialect that OpenRouter,
// Groq and Ollama (at /v1) all accept. One client, three backends: the
// only differences are the base URL, the credential, and the model name,
// which is exactly why the reviewer's zero-cost ollama path and the demo's
// hosted path exercise the same code.
type OpenAICompatible struct {
	name    string
	model   string
	baseURL string
	apiKey  string
	client  *http.Client
}

// NewOpenAICompatible is the constructor tests use to point the client at
// an httptest server.
func NewOpenAICompatible(name, model, baseURL, apiKey string, client *http.Client) *OpenAICompatible {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return &OpenAICompatible{name: name, model: model, baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, client: client}
}

func (p *OpenAICompatible) Name() string  { return p.name }
func (p *OpenAICompatible) Model() string { return p.model }
func (p *OpenAICompatible) Enabled() bool { return true }

type chatRequest struct {
	Model          string        `json:"model"`
	Messages       []chatMessage `json:"messages"`
	Temperature    float64       `json:"temperature"`
	MaxTokens      int           `json:"max_tokens,omitempty"`
	ResponseFormat *respFormat   `json:"response_format,omitempty"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type respFormat struct {
	Type string `json:"type"`
}

type chatResponse struct {
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Complete performs one chat completion at temperature 0 with a JSON
// response format requested. Temperature 0 is not determinism — a hosted
// model gives no such guarantee — but it is the least-varying setting
// available, and the caller validates the output against a schema anyway,
// so variance can only ever cost a fallback string, never a wrong decision.
func (p *OpenAICompatible) Complete(ctx context.Context, req Request) (Response, error) {
	body, err := json.Marshal(chatRequest{
		Model: p.model,
		Messages: []chatMessage{
			{Role: "system", Content: req.System},
			{Role: "user", Content: req.User},
		},
		Temperature:    0,
		MaxTokens:      req.MaxTokens,
		ResponseFormat: &respFormat{Type: "json_object"},
	})
	if err != nil {
		return Response{}, fmt.Errorf("llm: encoding request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Response{}, fmt.Errorf("llm: building request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	if p.name == string(config.AIProviderOpenRouter) {
		// OpenRouter attributes usage by these; harmless elsewhere but only
		// set where they mean something.
		httpReq.Header.Set("HTTP-Referer", "https://github.com/AyushK0808/colending-control-tower")
		httpReq.Header.Set("X-Title", "Co-lending Control Tower")
	}

	started := time.Now()
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return Response{Provider: p.name, Model: p.model, Latency: time.Since(started)}, fmt.Errorf("llm: %s: %w", p.name, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	latency := time.Since(started)
	if err != nil {
		return Response{Provider: p.name, Model: p.model, Latency: latency}, fmt.Errorf("llm: %s: reading response: %w", p.name, err)
	}
	if resp.StatusCode/100 != 2 {
		return Response{Provider: p.name, Model: p.model, Latency: latency},
			fmt.Errorf("llm: %s returned HTTP %d: %s", p.name, resp.StatusCode, truncate(string(raw), 300))
	}

	var parsed chatResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Response{Provider: p.name, Model: p.model, Latency: latency}, fmt.Errorf("llm: %s: malformed envelope: %w", p.name, err)
	}
	if parsed.Error != nil {
		return Response{Provider: p.name, Model: p.model, Latency: latency}, fmt.Errorf("llm: %s: %s", p.name, parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return Response{Provider: p.name, Model: p.model, Latency: latency}, fmt.Errorf("llm: %s returned no choices", p.name)
	}
	return Response{
		Text:     parsed.Choices[0].Message.Content,
		Provider: p.name,
		Model:    p.model,
		Latency:  latency,
	}, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
