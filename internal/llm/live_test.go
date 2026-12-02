package llm

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Live tests against real local models. They run only when asked:
//
//	LACUNA_LLM_LIVE=ollama:qwen3:0.6b            go test ./internal/llm -run Live   (Ollama at $LACUNA_LLM_URL or 127.0.0.1:11434)
//	LACUNA_LLM_LIVE=openai:qwen3:0.6b LACUNA_LLM_URL=http://127.0.0.1:11434/v1 …   (OpenAI-compatible, e.g. Ollama /v1 or llama-server)
//	LACUNA_LLM_LIVE=opencode:opencode/deepseek-v4.1-flash-free …                   (opencode CLI, free model)
//
// Each test asks for a JSON answer and an idea expansion and logs model, answer and latency
// (evidence in docs/llm.md).
func liveBackend(t *testing.T) Backend {
	spec := os.Getenv("LACUNA_LLM_LIVE")
	if spec == "" {
		t.Skip("set LACUNA_LLM_LIVE=<backend spec> to run against a real model")
	}
	c, err := ParseSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	c.URL = os.Getenv("LACUNA_LLM_URL")
	c.Timeout = 3 * time.Minute
	b, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLiveJSON(t *testing.T) {
	b := liveBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	start := time.Now()
	var v struct {
		Capital string `json:"capital"`
	}
	err := CompleteJSON(ctx, b, Request{Prompt: `What is the capital of France? Answer as JSON {"capital": "..."}.`, MaxTokens: 100}, &v)
	t.Logf("%s: %+v in %v", b.Name(), v, time.Since(start).Round(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(v.Capital), "paris") {
		t.Fatalf("capital = %q", v.Capital)
	}
}

func TestLiveExpand(t *testing.T) {
	b := liveBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	start := time.Now()
	qs, err := (&Expander{B: b}).Expand(ctx, "Alcubierre warp drive")
	t.Logf("%s: %q in %v", b.Name(), qs, time.Since(start).Round(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) < 2 {
		t.Fatalf("only %d sub-queries", len(qs))
	}
}
