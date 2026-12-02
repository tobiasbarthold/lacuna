// Package llm holds Lacuna's optional LLM backends. Nothing in the core needs them: they
// only improve "idea → problems" (sub-query expansion) and extract open questions from
// papers. Three interchangeable backends exist:
//
//   - ollama:   Ollama's native HTTP API (/api/chat) on a local or remote host
//   - openai:   any OpenAI-compatible /v1/chat/completions endpoint (llama-server, Ollama's
//     /v1, LM Studio, vLLM …), optional bearer key from $LACUNA_LLM_API_KEY
//   - opencode: the opencode CLI as a child process (`opencode run -m <model>`), e.g. with a
//     free opencode model; tool use is refused (the process is killed on the first tool call)
//
// Responses can be cached in the user DB (table llm_cache, see Cached).
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Request is one completion request.
type Request struct {
	System    string  // optional system prompt
	Prompt    string  // user message
	JSON      bool    // ask the backend for JSON output where supported
	Schema    []byte  // optional JSON schema of the answer (Ollama structured outputs; implies JSON)
	MaxTokens int     // 0 = backend default
	Temp      float64 // sampling temperature (0 = deterministic where supported)
}

// Backend completes prompts. Implementations are safe for concurrent use.
type Backend interface {
	// Name identifies backend and model, e.g. "ollama:qwen3:0.6b".
	Name() string
	// Complete returns the model's answer (thinking blocks removed).
	Complete(ctx context.Context, req Request) (string, error)
}

// ErrNoBackend is returned when no backend is configured.
var ErrNoBackend = errors.New("no LLM backend configured (set --llm or $LACUNA_LLM, e.g. ollama:qwen3:4b)")

// Backend kinds.
const (
	KindOllama   = "ollama"
	KindOpenAI   = "openai"
	KindOpenCode = "opencode"
	KindNone     = "none"
)

// Defaults per backend kind.
const (
	DefaultOllamaURL     = "http://127.0.0.1:11434"
	DefaultOpenAIURL     = "http://127.0.0.1:8080/v1" // llama-server
	DefaultOpenCodeModel = "opencode/deepseek-v4.1-flash-free"
	DefaultTimeout       = 120 * time.Second
)

// Config selects and configures a backend.
type Config struct {
	Kind    string        `json:"kind"`              // ollama | openai | opencode | none ("" = none)
	Model   string        `json:"model,omitempty"`   // model name; ollama: empty = first installed model
	URL     string        `json:"url,omitempty"`     // base URL (ollama, openai)
	APIKey  string        `json:"-"`                 // openai bearer key (never stored)
	Bin     string        `json:"bin,omitempty"`     // opencode binary (default "opencode" on $PATH)
	Timeout time.Duration `json:"timeout,omitempty"` // per request (default DefaultTimeout)
}

// Enabled reports whether a backend is selected.
func (c Config) Enabled() bool { return c.Kind != "" && c.Kind != KindNone }

// ParseSpec parses a backend spec "kind[:model]" such as "ollama:qwen3:4b",
// "openai:qwen3-4b" or "opencode:opencode/deepseek-v4.1-flash-free". "none" or "" disables.
func ParseSpec(spec string) (Config, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" || spec == KindNone || spec == "off" {
		return Config{Kind: KindNone}, nil
	}
	kind, model, _ := strings.Cut(spec, ":")
	kind = strings.ToLower(kind)
	switch kind {
	case KindOllama, KindOpenAI, KindOpenCode:
	case "openai-compatible", "llama-server", "lmstudio":
		kind = KindOpenAI
	default:
		return Config{}, fmt.Errorf("unknown LLM backend %q (ollama, openai, opencode, none)", kind)
	}
	return Config{Kind: kind, Model: strings.TrimSpace(model)}, nil
}

// Spec is the inverse of ParseSpec.
func (c Config) Spec() string {
	if !c.Enabled() {
		return KindNone
	}
	if c.Model == "" {
		return c.Kind
	}
	return c.Kind + ":" + c.Model
}

// Env variables read by FromEnv.
const (
	EnvBackend = "LACUNA_LLM"         // spec, e.g. ollama:qwen3:4b
	EnvURL     = "LACUNA_LLM_URL"     // base URL
	EnvKey     = "LACUNA_LLM_API_KEY" // OpenAI-compatible bearer key
	EnvTimeout = "LACUNA_LLM_TIMEOUT" // Go duration, e.g. 90s
	EnvBin     = "LACUNA_OPENCODE_BIN"
)

// FromEnv overlays environment settings on base (flags override env; env overrides prefs).
func FromEnv(base Config, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	c := base
	if s := getenv(EnvBackend); s != "" {
		p, err := ParseSpec(s)
		if err != nil {
			return c, fmt.Errorf("$%s: %w", EnvBackend, err)
		}
		if p.Kind != c.Kind {
			c.URL = ""
		}
		c.Kind, c.Model = p.Kind, p.Model
	}
	if s := getenv(EnvURL); s != "" {
		c.URL = s
	}
	if s := getenv(EnvKey); s != "" {
		c.APIKey = s
	}
	if s := getenv(EnvBin); s != "" {
		c.Bin = s
	}
	if s := getenv(EnvTimeout); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return c, fmt.Errorf("$%s: %w", EnvTimeout, err)
		}
		c.Timeout = d
	}
	return c, nil
}

// New builds the backend described by c. It does not contact the backend.
func New(c Config) (Backend, error) {
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	switch c.Kind {
	case "", KindNone:
		return nil, ErrNoBackend
	case KindOllama:
		if c.URL == "" {
			c.URL = DefaultOllamaURL
		}
		return &Ollama{URL: c.URL, Model: c.Model, Timeout: c.Timeout}, nil
	case KindOpenAI:
		if c.URL == "" {
			c.URL = DefaultOpenAIURL
		}
		return &OpenAI{URL: c.URL, Model: c.Model, Key: c.APIKey, Timeout: c.Timeout}, nil
	case KindOpenCode:
		if c.Model == "" {
			c.Model = DefaultOpenCodeModel
		}
		return &OpenCode{Bin: c.Bin, Model: c.Model, Timeout: c.Timeout}, nil
	}
	return nil, fmt.Errorf("unknown LLM backend %q", c.Kind)
}

// ErrOpenCodeUntrusted is returned when untrusted text (paper HTML, abstracts) would be sent
// to the opencode backend.
var ErrOpenCodeUntrusted = errors.New("the opencode backend only handles ideas you type yourself; " +
	"use ollama or an OpenAI-compatible backend for paper questions")

// UntrustedInputOK reports whether backend b may receive untrusted text (crawled papers,
// community contributions). opencode runs an agent CLI whose tools Lacuna cannot switch off
// without losing the free tier and can only stop after the first tool event, so a prompt
// injection in a paper could make it read a file or fetch a URL once before the kill
// (docs/llm.md, "opencode and untrusted text"). Ollama and OpenAI-compatible endpoints only
// return text and are fine.
func UntrustedInputOK(b Backend) error {
	if b != nil && strings.HasPrefix(b.Name(), KindOpenCode+":") {
		return ErrOpenCodeUntrusted
	}
	return nil
}

// ---- response helpers ----

var reThink = regexp.MustCompile(`(?s)<think>.*?</think>`)

// CleanResponse removes thinking blocks and surrounding whitespace.
func CleanResponse(s string) string {
	s = reThink.ReplaceAllString(s, "")
	if i := strings.Index(s, "</think>"); i >= 0 { // unterminated opening tag cut off by the backend
		s = s[i+len("</think>"):]
	}
	return strings.TrimSpace(s)
}

// ExtractJSON returns the first complete JSON object or array in s (code fences and prose
// around it are ignored).
func ExtractJSON(s string) (string, error) {
	s = CleanResponse(s)
	for i := 0; i < len(s); i++ {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		var raw json.RawMessage
		if err := dec.Decode(&raw); err == nil {
			return string(raw), nil
		}
	}
	return "", fmt.Errorf("no JSON in response %q", truncate(s, 120))
}

// CompleteJSON runs req (with JSON set) and decodes the first JSON value of the answer into v.
// A response without valid JSON is retried once.
func CompleteJSON(ctx context.Context, b Backend, req Request, v any) error {
	req.JSON = true
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := b.Complete(ctx, req)
		if err != nil {
			return err
		}
		raw, err := ExtractJSON(resp)
		if err == nil {
			if err = json.Unmarshal([]byte(raw), v); err == nil {
				return nil
			}
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("%s: %w", b.Name(), lastErr)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// HTTPError is a non-2xx answer of an HTTP backend.
type HTTPError struct {
	Backend string
	Status  int
	Body    string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s: HTTP %d: %s", e.Backend, e.Status, truncate(strings.TrimSpace(e.Body), 200))
}
