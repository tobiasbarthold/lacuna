package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/store"
)

func TestParseSpec(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Config
		err  bool
	}{
		{"", Config{Kind: KindNone}, false},
		{"none", Config{Kind: KindNone}, false},
		{"ollama", Config{Kind: KindOllama}, false},
		{"ollama:qwen3:0.6b", Config{Kind: KindOllama, Model: "qwen3:0.6b"}, false},
		{"openai:qwen3-4b", Config{Kind: KindOpenAI, Model: "qwen3-4b"}, false},
		{"llama-server", Config{Kind: KindOpenAI}, false},
		{"opencode:opencode/deepseek-v4.1-flash-free", Config{Kind: KindOpenCode, Model: "opencode/deepseek-v4.1-flash-free"}, false},
		{"gpt", Config{}, true},
	} {
		got, err := ParseSpec(tc.in)
		if (err != nil) != tc.err || !tc.err && got != tc.want {
			t.Errorf("ParseSpec(%q) = %+v, %v; want %+v", tc.in, got, err, tc.want)
		}
	}
	if s := (Config{Kind: KindOllama, Model: "qwen3:4b"}).Spec(); s != "ollama:qwen3:4b" {
		t.Errorf("Spec = %q", s)
	}
}

func TestFromEnvAndNew(t *testing.T) {
	env := map[string]string{EnvBackend: "openai:m1", EnvURL: "http://127.0.0.1:9/v1", EnvKey: "k", EnvTimeout: "5s"}
	c, err := FromEnv(Config{Kind: KindOllama, URL: "http://x"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != KindOpenAI || c.Model != "m1" || c.URL != "http://127.0.0.1:9/v1" || c.APIKey != "k" || c.Timeout != 5*time.Second {
		t.Fatalf("FromEnv = %+v", c)
	}
	b, err := New(c)
	if err != nil || b.Name() != "openai:m1" {
		t.Fatalf("New = %v, %v", b, err)
	}
	if _, err := New(Config{}); !errors.Is(err, ErrNoBackend) {
		t.Fatalf("New(none) err = %v", err)
	}
	if b, _ := New(Config{Kind: KindOpenCode}); b.Name() != "opencode:"+DefaultOpenCodeModel {
		t.Fatalf("opencode default name %q", b.Name())
	}
	if _, err := FromEnv(Config{}, func(k string) string { return map[string]string{EnvBackend: "bogus"}[k] }); err == nil {
		t.Fatal("bogus backend accepted")
	}
}

func TestExtractJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1}`: `{"a":1}`,
		"<think>hmm {no}</think>\n```json\n[1,2]\n```": `[1,2]`,
		`Sure! Here: {"queries": ["x"]} hope it helps`: `{"queries": ["x"]}`,
		`{broken {"ok":true}`:                          `{"ok":true}`,
	} {
		got, err := ExtractJSON(in)
		if err != nil || got != want {
			t.Errorf("ExtractJSON(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := ExtractJSON("no json here"); err == nil {
		t.Error("expected error")
	}
	if got := CleanResponse("<think>\nx\n</think>\n\nanswer"); got != "answer" {
		t.Errorf("CleanResponse = %q", got)
	}
}

func TestOllamaFixture(t *testing.T) {
	var calls, thinkRejected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Write([]byte(`{"models":[{"name":"tiny:1b"},{"name":"other:2b"}]}`))
		case "/api/chat":
			calls.Add(1)
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			if in["model"] != "tiny:1b" || in["stream"] != false || in["format"] != "json" {
				t.Errorf("request %v", in)
			}
			if _, ok := in["think"]; ok && thinkRejected.Load() == 0 {
				thinkRejected.Add(1)
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"\"tiny:1b\" does not support thinking"}`))
				return
			}
			msgs := in["messages"].([]any)
			if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" {
				t.Errorf("messages %v", msgs)
			}
			opts := in["options"].(map[string]any)
			if opts["num_predict"].(float64) != 50 {
				t.Errorf("options %v", opts)
			}
			w.Write([]byte(`{"message":{"role":"assistant","content":"<think>x</think>{\"queries\":[\"a\"]}"},"done":true}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	b, _ := New(Config{Kind: KindOllama, URL: srv.URL})
	got, err := b.Complete(context.Background(), Request{System: "s", Prompt: "p", JSON: true, MaxTokens: 50})
	if err != nil || got != `{"queries":["a"]}` {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if b.Name() != "ollama:tiny:1b" || calls.Load() != 2 || thinkRejected.Load() != 1 {
		t.Fatalf("name %q calls %d rejected %d", b.Name(), calls.Load(), thinkRejected.Load())
	}
	// error status surfaces as HTTPError
	b2 := &Ollama{URL: srv.URL + "/nope", Model: "m"}
	if _, err := b2.Complete(context.Background(), Request{Prompt: "p"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestOpenAIFixture(t *testing.T) {
	var formatRejected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sekret" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"local-model"}]}`))
		case "/v1/chat/completions":
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in)
			if in["model"] != "local-model" || in["max_tokens"].(float64) != 10 {
				t.Errorf("request %v", in)
			}
			if _, ok := in["response_format"]; ok {
				formatRejected.Add(1)
				w.WriteHeader(400)
				w.Write([]byte(`{"error":{"message":"response_format not supported"}}`))
				return
			}
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":" [1, 2] "}}]}`))
		}
	}))
	defer srv.Close()
	b, _ := New(Config{Kind: KindOpenAI, URL: srv.URL + "/v1/", APIKey: "sekret"})
	var v []int
	if err := CompleteJSON(context.Background(), b, Request{Prompt: "p", MaxTokens: 10}, &v); err != nil || !reflect.DeepEqual(v, []int{1, 2}) {
		t.Fatalf("CompleteJSON = %v, %v", v, err)
	}
	if b.Name() != "openai:local-model" || formatRejected.Load() != 1 {
		t.Fatalf("name %q rejected %d", b.Name(), formatRejected.Load())
	}
	bad, _ := New(Config{Kind: KindOpenAI, URL: srv.URL + "/v1", Model: "m"})
	_, err := bad.Complete(context.Background(), Request{Prompt: "p"})
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 401 {
		t.Fatalf("want 401, got %v", err)
	}
}

// fakeOpencode writes a shell script that prints the given JSON event lines and records its
// arguments and working directory.
func fakeOpencode(t *testing.T, lines ...string) (bin, argsFile string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake opencode binary is a shell script")
	}
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\npwd >> " + argsFile + "\nls -A >> " + argsFile + "\n")
	for _, l := range lines {
		sb.WriteString("echo '" + l + "'\n")
	}
	sb.WriteString("sleep 0.1\n")
	bin = filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte(sb.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, argsFile
}

func TestOpenCodeFixture(t *testing.T) {
	bin, argsFile := fakeOpencode(t,
		`{"type":"step_start","part":{"type":"step-start"}}`,
		`not json`,
		`{"type":"text","part":{"type":"text","text":"{\"queries\": [\"x\", \"y\"]}"}}`,
		`{"type":"step_finish","part":{"type":"step-finish","reason":"stop","cost":0}}`)
	b := &OpenCode{Bin: bin, Model: "opencode/free-model", Timeout: 10 * time.Second}
	got, err := b.Complete(context.Background(), Request{System: "sys", Prompt: "the prompt", JSON: true})
	if err != nil || got != `{"queries": ["x", "y"]}` {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	args, _ := os.ReadFile(argsFile)
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	want := []string{"run", "--archived", "--format", "json", "--agent", "plan", "-m", "opencode/free-model"}
	if !reflect.DeepEqual(lines[:len(want)], want) {
		t.Fatalf("args %q", lines)
	}
	if !strings.Contains(string(args), "the prompt") || !strings.Contains(string(args), "Do not use any tools") {
		t.Fatalf("prompt missing: %s", args)
	}
	if last := lines[len(lines)-1]; !strings.Contains(last, "lacuna-opencode-") {
		t.Fatalf("not run in a fresh empty temp dir (last line %q)", last)
	}

	// tool use aborts
	bin, _ = fakeOpencode(t,
		`{"type":"tool_use","part":{"type":"tool","tool":"read"}}`,
		`{"type":"text","part":{"type":"text","text":"secret file content"}}`)
	b.Bin = bin
	if _, err := b.Complete(context.Background(), Request{Prompt: "p"}); !errors.Is(err, ErrToolUse) {
		t.Fatalf("tool use: err = %v", err)
	}
	// provider errors surface
	bin, _ = fakeOpencode(t, `{"type":"error","error":{"type":"provider.free-limit","message":"Free usage limit reached."}}`)
	b.Bin = bin
	if _, err := b.Complete(context.Background(), Request{Prompt: "p"}); err == nil || !strings.Contains(err.Error(), "free-limit") {
		t.Fatalf("error event: err = %v", err)
	}
	// missing binary
	b.Bin = filepath.Join(t.TempDir(), "missing")
	if _, err := b.Complete(context.Background(), Request{Prompt: "p"}); err == nil {
		t.Fatal("missing binary: no error")
	}
}

type countingBackend struct {
	n    atomic.Int32
	resp string
	err  error
}

func (c *countingBackend) Name() string { return "fake:m" }
func (c *countingBackend) Complete(ctx context.Context, r Request) (string, error) {
	c.n.Add(1)
	return c.resp, c.err
}

func TestCacheAndPrefs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "user.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fb := &countingBackend{resp: "hello"}
	c := &Cached{Backend: fb, DB: st.DB}
	for i := 0; i < 3; i++ {
		if got, err := c.Complete(ctx, Request{Prompt: "p"}); err != nil || got != "hello" {
			t.Fatalf("Complete = %q, %v", got, err)
		}
	}
	if fb.n.Load() != 1 {
		t.Fatalf("backend called %d times, want 1", fb.n.Load())
	}
	if _, err := c.Complete(ctx, Request{Prompt: "other"}); err != nil || fb.n.Load() != 2 {
		t.Fatalf("different prompt not passed through")
	}
	var backend, model string
	st.DB.QueryRow(`SELECT backend, model FROM llm_cache LIMIT 1`).Scan(&backend, &model)
	if backend != "fake" || model != "m" {
		t.Fatalf("cache row %q %q", backend, model)
	}
	fb.err = errors.New("down")
	if _, err := c.Complete(ctx, Request{Prompt: "fails"}); err == nil {
		t.Fatal("error not returned")
	}
	if _, err := c.Complete(ctx, Request{Prompt: "fails"}); err == nil || fb.n.Load() != 4 {
		t.Fatal("failure was cached")
	}

	if got, _ := FromPrefs(ctx, st.DB); got.Enabled() {
		t.Fatalf("empty prefs enabled: %+v", got)
	}
	if err := SavePrefs(ctx, st.DB, Config{Kind: KindOllama, Model: "qwen3:4b", URL: "http://127.0.0.1:11434"}); err != nil {
		t.Fatal(err)
	}
	got, err := FromPrefs(ctx, st.DB)
	if err != nil || got.Kind != KindOllama || got.Model != "qwen3:4b" || got.URL != "http://127.0.0.1:11434" {
		t.Fatalf("FromPrefs = %+v, %v", got, err)
	}
	SavePrefs(ctx, st.DB, Config{Kind: KindNone})
	if got, _ := FromPrefs(ctx, st.DB); got.Enabled() {
		t.Fatalf("prefs not cleared: %+v", got)
	}
}

func TestExpander(t *testing.T) {
	ctx := context.Background()
	for resp, want := range map[string][]string{
		`{"queries": ["exotic matter", "Exotic matter", "energy conditions", "", "warp drive"]}`: {"exotic matter", "energy conditions"},
		`["a b", {"query": "c d"}]`:              {"a b", "c d"},
		`{"concepts": ["quantum inequalities"]}`: {"quantum inequalities"},
	} {
		e := &Expander{B: &countingBackend{resp: resp}}
		got, err := e.Expand(ctx, "Warp drive")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Expand(%s) = %q, %v; want %q", resp, got, err, want)
		}
	}
	e := &Expander{B: &countingBackend{resp: "I cannot help"}}
	if _, err := e.Expand(ctx, "x"); err == nil {
		t.Error("non-JSON answer accepted")
	}
	if p := ExpandPrompt("Alcubierre warp drive", 6); !strings.Contains(p, `"Alcubierre warp drive"`) || strings.Contains(strings.ToLower(p), "exotic") {
		t.Errorf("prompt leaks eval vocabulary or misses the idea: %s", p)
	}
}

func TestUntrustedInputOK(t *testing.T) {
	oc, _ := New(Config{Kind: KindOpenCode})
	if err := UntrustedInputOK(oc); !errors.Is(err, ErrOpenCodeUntrusted) {
		t.Fatalf("opencode must not get untrusted text: %v", err)
	}
	if err := UntrustedInputOK(&Cached{Backend: oc}); !errors.Is(err, ErrOpenCodeUntrusted) {
		t.Fatalf("cached opencode: %v", err)
	}
	ol, _ := New(Config{Kind: KindOllama, Model: "m"})
	if err := UntrustedInputOK(ol); err != nil {
		t.Fatalf("ollama: %v", err)
	}
}
