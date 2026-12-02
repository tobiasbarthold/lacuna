package server

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/idea"
	"github.com/tobiasbarthold/lacuna/internal/llm"
)

// LLM backend for idea expansion, changeable from the UI at runtime (no restart): the saved
// choice lives in the user DB prefs (llm, llm_url), the environment overrides it (docs/llm.md).

// ideaExpander returns the current idea expander (nil = embeddings + full text only).
func (s *Server) ideaExpander() idea.Expander {
	s.expMu.RLock()
	defer s.expMu.RUnlock()
	return s.exp
}

func (s *Server) getenv(k string) string {
	if s.opt.Getenv != nil {
		return s.opt.Getenv(k)
	}
	return os.Getenv(k)
}

// applyLLM (re)builds the idea expander from the saved choice and the environment.
func (s *Server) applyLLM(ctx context.Context) {
	c, err := llm.FromPrefs(ctx, s.user.DB)
	if err == nil {
		c, err = llm.FromEnv(c, s.getenv)
	}
	var exp idea.Expander
	if err == nil && c.Enabled() {
		newBackend := s.opt.NewLLMBackend
		if newBackend == nil {
			newBackend = llm.New
		}
		var b llm.Backend
		if b, err = newBackend(c); err == nil {
			exp = &llm.Expander{B: &llm.Cached{Backend: b, DB: s.user.DB}}
			s.opt.Logf("serve: idea expansion via %s", b.Name())
		}
	}
	s.expMu.Lock()
	s.exp, s.expCfg, s.expErr = exp, c, ""
	if err != nil {
		s.expErr = err.Error()
		s.opt.Logf("serve: LLM backend: %v", err)
	}
	s.expMu.Unlock()
}

type llmStatus struct {
	Enabled  bool   `json:"enabled"`
	Spec     string `json:"spec"`     // effective backend, e.g. ollama:qwen3:4b, or none
	Kind     string `json:"kind"`     // ollama | openai | opencode | none
	Model    string `json:"model"`    // "" = backend default
	URL      string `json:"url"`      // base URL (ollama, openai)
	Expander string `json:"expander"` // name of the running expander ("" = none)
	Error    string `json:"error,omitempty"`
	// SavedSpec/SavedURL are the choice stored by the UI or `lacuna llm set`.
	SavedSpec string `json:"saved_spec"`
	SavedURL  string `json:"saved_url"`
	// EnvOverride names environment variables that override the saved choice.
	EnvOverride  []string          `json:"env_override,omitempty"`
	Configurable bool              `json:"configurable"` // false when the server runs with a fixed expander
	Defaults     map[string]string `json:"defaults"`
}

func (s *Server) llmStatus(ctx context.Context) llmStatus {
	s.expMu.RLock()
	c, exp, errStr := s.expCfg, s.exp, s.expErr
	s.expMu.RUnlock()
	st := llmStatus{Enabled: exp != nil, Spec: c.Spec(), Kind: c.Kind, Model: c.Model, URL: c.URL, Error: errStr,
		Configurable: s.opt.Expander == nil && s.opt.LLM,
		Defaults:     map[string]string{"ollama": llm.DefaultOllamaURL, "openai": llm.DefaultOpenAIURL, "opencode_model": llm.DefaultOpenCodeModel}}
	if st.Kind == "" {
		st.Kind = llm.KindNone
	}
	if exp != nil {
		st.Expander = exp.Name()
	}
	if saved, err := llm.FromPrefs(ctx, s.user.DB); err == nil {
		st.SavedSpec, st.SavedURL = saved.Spec(), saved.URL
	}
	for _, k := range []string{llm.EnvBackend, llm.EnvURL} {
		if s.getenv(k) != "" {
			st.EnvOverride = append(st.EnvOverride, k)
		}
	}
	return st
}

func (s *Server) handleLLMGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.llmStatus(r.Context()))
}

// handleLLMSet saves a new backend choice {"spec": "ollama:qwen3:4b", "url": ""} and applies
// it immediately. A URL chosen in the UI must point to this machine (loopback) or equal
// $LACUNA_LLM_URL: an API key from $LACUNA_LLM_API_KEY is never sent to an endpoint picked in
// the browser.
func (s *Server) handleLLMSet(w http.ResponseWriter, r *http.Request) {
	if !s.opt.LLM || s.opt.Expander != nil {
		writeErr(w, http.StatusConflict, "this Lacuna instance runs with a fixed LLM backend")
		return
	}
	var req struct {
		Spec string `json:"spec"`
		URL  string `json:"url"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "need {spec, url}")
		return
	}
	c, err := llm.ParseSpec(req.Spec)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	if c.Kind == llm.KindOpenCode || !c.Enabled() {
		req.URL = ""
	}
	if req.URL != "" {
		if msg := checkLLMURL(req.URL, s.getenv(llm.EnvURL)); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
		c.URL = req.URL
	}
	if err := llm.SavePrefs(r.Context(), s.user.DB, c); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.applyLLM(r.Context())
	writeJSON(w, s.llmStatus(r.Context()))
}

// checkLLMURL validates a backend URL from the UI ("" = ok).
func checkLLMURL(raw, envURL string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "the URL must be http(s)://host[:port][/path]"
	}
	if envURL != "" && strings.TrimSuffix(raw, "/") == strings.TrimSuffix(envURL, "/") {
		return ""
	}
	h := u.Hostname()
	if h == "localhost" {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return ""
	}
	return "from the UI only local endpoints (localhost, 127.0.0.1, ::1) can be set; use $LACUNA_LLM_URL or `lacuna llm set --llm-url` for other hosts"
}

// handleLLMTest expands a sample idea with the current backend (a quick end-to-end check).
func (s *Server) handleLLMTest(w http.ResponseWriter, r *http.Request) {
	exp := s.ideaExpander()
	if exp == nil {
		writeErr(w, http.StatusConflict, "no LLM backend is selected")
		return
	}
	var req struct {
		Idea string `json:"idea"`
	}
	_ = readJSON(r, &req)
	if strings.TrimSpace(req.Idea) == "" {
		req.Idea = "Alcubierre warp drive"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	start := time.Now()
	qs, err := exp.Expand(ctx, req.Idea)
	out := map[string]any{"backend": exp.Name(), "idea": req.Idea, "queries": qs, "ms": time.Since(start).Milliseconds()}
	if err != nil {
		out["error"] = err.Error()
	}
	writeJSON(w, out)
}
