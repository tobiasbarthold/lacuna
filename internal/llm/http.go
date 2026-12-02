package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// LLM endpoints are local services or APIs the user chose, not crawled sites, so they use a
// plain HTTP client (no robots.txt, no response cache) with per-request timeouts.
var httpClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	MaxIdleConnsPerHost:   4,
	IdleConnTimeout:       90 * time.Second,
	ResponseHeaderTimeout: 0, // generation can take long; the request context bounds it
}}

func postJSON(ctx context.Context, backend, url string, headers map[string]string, in, out any, timeout time.Duration) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", backend, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", backend, err)
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Backend: backend, Status: resp.StatusCode, Body: string(data)}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s: decode response: %w", backend, err)
	}
	return nil
}

func getJSON(ctx context.Context, backend, url string, headers map[string]string, out any, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", backend, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &HTTPError{Backend: backend, Status: resp.StatusCode, Body: string(data)}
	}
	return json.Unmarshal(data, out)
}

// ---- Ollama ----

// Ollama talks to Ollama's native API (POST /api/chat, GET /api/tags).
type Ollama struct {
	URL     string // e.g. http://127.0.0.1:11434
	Model   string // empty: the first installed model (resolved once)
	Timeout time.Duration

	once     sync.Once
	resolved string
	err      error
}

// Name implements Backend.
func (o *Ollama) Name() string {
	m := o.Model
	if m == "" {
		m = o.resolved
	}
	if m == "" {
		m = "auto"
	}
	return KindOllama + ":" + m
}

func (o *Ollama) base() string { return strings.TrimRight(o.URL, "/") }

func (o *Ollama) model(ctx context.Context) (string, error) {
	if o.Model != "" {
		return o.Model, nil
	}
	o.once.Do(func() {
		ms, err := o.Models(ctx)
		if err != nil {
			o.err = err
			return
		}
		if len(ms) == 0 {
			o.err = fmt.Errorf("ollama: no model installed (run: ollama pull qwen3:4b)")
			return
		}
		o.resolved = ms[0]
	})
	return o.resolved, o.err
}

// Models lists the installed models (GET /api/tags).
func (o *Ollama) Models(ctx context.Context) ([]string, error) {
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := getJSON(ctx, "ollama", o.base()+"/api/tags", nil, &tags, 15*time.Second); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range tags.Models {
		out = append(out, m.Name)
	}
	return out, nil
}

type ollamaMsg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Complete implements Backend.
func (o *Ollama) Complete(ctx context.Context, r Request) (string, error) {
	model, err := o.model(ctx)
	if err != nil {
		return "", err
	}
	var msgs []ollamaMsg
	if r.System != "" {
		msgs = append(msgs, ollamaMsg{"system", r.System})
	}
	msgs = append(msgs, ollamaMsg{"user", r.Prompt})
	opts := map[string]any{"temperature": r.Temp, "seed": 7}
	if r.MaxTokens > 0 {
		opts["num_predict"] = r.MaxTokens
	}
	in := map[string]any{"model": model, "messages": msgs, "stream": false, "options": opts, "think": false}
	if len(r.Schema) > 0 {
		in["format"] = json.RawMessage(r.Schema)
	} else if r.JSON {
		in["format"] = "json"
	}
	var out struct {
		Message ollamaMsg `json:"message"`
		Error   string    `json:"error"`
	}
	err = postJSON(ctx, "ollama", o.base()+"/api/chat", nil, in, &out, o.Timeout)
	var he *HTTPError
	if err != nil && asHTTP(err, &he) && he.Status == http.StatusBadRequest && strings.Contains(he.Body, "think") {
		// models without a thinking switch reject "think"; retry without it
		delete(in, "think")
		err = postJSON(ctx, "ollama", o.base()+"/api/chat", nil, in, &out, o.Timeout)
	}
	if err != nil {
		return "", err
	}
	if out.Error != "" {
		return "", fmt.Errorf("ollama: %s", out.Error)
	}
	return CleanResponse(out.Message.Content), nil
}

func asHTTP(err error, target **HTTPError) bool {
	he, ok := err.(*HTTPError)
	if ok {
		*target = he
	}
	return ok
}

// ---- OpenAI-compatible ----

// OpenAI talks to an OpenAI-compatible chat completions endpoint (llama-server, Ollama /v1,
// LM Studio, vLLM …). URL is the API base including /v1.
type OpenAI struct {
	URL     string
	Model   string // empty: the first model of GET /models (llama-server serves one)
	Key     string // optional bearer token
	Timeout time.Duration

	once     sync.Once
	resolved string
	err      error
}

// Name implements Backend.
func (o *OpenAI) Name() string {
	m := o.Model
	if m == "" {
		m = o.resolved
	}
	if m == "" {
		m = "auto"
	}
	return KindOpenAI + ":" + m
}

func (o *OpenAI) headers() map[string]string {
	if o.Key == "" {
		return nil
	}
	return map[string]string{"Authorization": "Bearer " + o.Key}
}

func (o *OpenAI) base() string { return strings.TrimRight(o.URL, "/") }

// Models lists GET /models.
func (o *OpenAI) Models(ctx context.Context) ([]string, error) {
	var ms struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := getJSON(ctx, "openai", o.base()+"/models", o.headers(), &ms, 15*time.Second); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range ms.Data {
		out = append(out, m.ID)
	}
	return out, nil
}

func (o *OpenAI) model(ctx context.Context) (string, error) {
	if o.Model != "" {
		return o.Model, nil
	}
	o.once.Do(func() {
		ms, err := o.Models(ctx)
		if err != nil {
			o.err = err
			return
		}
		if len(ms) == 0 {
			o.err = fmt.Errorf("openai: the server lists no model; set one with --llm openai:<model>")
			return
		}
		o.resolved = ms[0]
	})
	return o.resolved, o.err
}

// Complete implements Backend.
func (o *OpenAI) Complete(ctx context.Context, r Request) (string, error) {
	model, err := o.model(ctx)
	if err != nil {
		return "", err
	}
	var msgs []ollamaMsg
	if r.System != "" {
		msgs = append(msgs, ollamaMsg{"system", r.System})
	}
	msgs = append(msgs, ollamaMsg{"user", r.Prompt})
	in := map[string]any{"model": model, "messages": msgs, "temperature": r.Temp, "seed": 7, "stream": false}
	if r.MaxTokens > 0 {
		in["max_tokens"] = r.MaxTokens
	}
	if r.JSON {
		in["response_format"] = map[string]string{"type": "json_object"}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	err = postJSON(ctx, "openai", o.base()+"/chat/completions", o.headers(), in, &out, o.Timeout)
	var he *HTTPError
	if err != nil && r.JSON && asHTTP(err, &he) && he.Status == http.StatusBadRequest {
		// some servers reject response_format; the prompt asks for JSON anyway
		delete(in, "response_format")
		err = postJSON(ctx, "openai", o.base()+"/chat/completions", o.headers(), in, &out, o.Timeout)
	}
	if err != nil {
		return "", err
	}
	if out.Error != nil {
		return "", fmt.Errorf("openai: %s", out.Error.Message)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("openai: empty response")
	}
	return CleanResponse(out.Choices[0].Message.Content), nil
}
