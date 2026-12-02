package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/contrib"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// fakeGitHub records the API calls of the app's GitHub flows.
type fakeGitHub struct {
	mu        sync.Mutex
	calls     []string
	issues    []map[string]any // created issues (request bodies)
	voteIssue int              // existing vote issue (0 = none)
}

func (f *fakeGitHub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/repos/") || r.URL.Path == "/user" || r.URL.Path == "/search/issues" {
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(401)
				io.WriteString(w, `{"message":"Bad credentials"}`)
				return
			}
		}
		switch {
		case r.URL.Path == "/login/device/code":
			io.WriteString(w, `{"device_code":"dev","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":1}`)
		case r.URL.Path == "/login/oauth/access_token":
			io.WriteString(w, `{"access_token":"tok","token_type":"bearer","scope":"public_repo"}`)
		case r.URL.Path == "/user":
			io.WriteString(w, `{"login":"alice"}`)
		case r.URL.Path == "/search/issues":
			if f.voteIssue == 0 {
				io.WriteString(w, `{"items":[]}`)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"number": f.voteIssue, "state": "open",
				"title": "[Vote] Twin prime conjecture [problem:fc:twin]"}}})
		case r.Method == "POST" && r.URL.Path == "/repos/o/r/issues":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.issues = append(f.issues, body)
			n := 40 + len(f.issues)
			if strings.HasPrefix(body["title"].(string), "[Vote]") {
				f.voteIssue = n
			}
			json.NewEncoder(w).Encode(map[string]any{"number": n, "html_url": "https://github.com/o/r/issues/" + itoa(n)})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/reactions"):
			io.WriteString(w, `{"id":7}`)
		case r.Method == "DELETE" && strings.Contains(r.URL.Path, "/reactions/"):
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected GitHub call %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func newGitHubServer(t *testing.T, dir string, gh *fakeGitHub) *testServer {
	t.Helper()
	srv := httptest.NewServer(gh.handler(t))
	t.Cleanup(srv.Close)
	ts := &testServer{t: t, now: ref.Add(time.Hour)}
	s, err := New(context.Background(), Options{
		DataDir:     dir,
		LoadEncoder: func(context.Context) (Encoder, error) { return hashEncoder{}, nil },
		Static:      fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
		Now:         func() time.Time { return ts.now },
		GitHub: GitHubOptions{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}),
			API: srv.URL, Base: srv.URL, Repo: "o/r", Sleep: func(context.Context, time.Duration) error { return nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ts.s = s
	return ts
}

// TestContributeWithoutLogin: every action falls back to GitHub's prefilled issue form.
func TestContributeWithoutLogin(t *testing.T) {
	gh := &fakeGitHub{}
	ts := newGitHubServer(t, fixture(t), gh)
	var st map[string]any
	ts.get("/api/github", &st)
	if st["logged_in"] != false || st["scope"] != "public_repo" {
		t.Fatalf("status: %v", st)
	}
	code, b := ts.do("POST", "/api/contribute", map[string]any{"kind": "correction",
		"values": map[string]string{"problem": "fc:twin", "field": "status", "value": "solved", "evidence": "https://arxiv.org/abs/1"}})
	var res map[string]any
	json.Unmarshal(b, &res)
	u, _ := res["url"].(string)
	if code != 200 || res["created"] != false || !strings.HasPrefix(u, "https://github.com/o/r/issues/new?") ||
		!strings.Contains(u, "template=correction.yml") || !strings.Contains(u, "value=solved") {
		t.Fatalf("fallback: %d %s", code, b)
	}
	code, b = ts.do("POST", "/api/vote", map[string]any{"kind": "problem", "id": "fc:twin", "vote": "up"})
	json.Unmarshal(b, &res)
	if code != 200 || res["voted"] != false || !strings.Contains(res["url"].(string), "template=vote.yml") {
		t.Fatalf("vote fallback: %d %s", code, b)
	}
	if code, _ := ts.do("POST", "/api/contribute", map[string]any{"kind": "new-problem", "values": map[string]string{"title": "x"}}); code != 400 {
		t.Fatalf("missing fields: %d", code)
	}
	if len(gh.calls) != 0 {
		t.Fatalf("no GitHub calls without login: %v", gh.calls)
	}
}

// TestGitHubLoginContributeVote drives the device flow, an issue and a vote change against a fake GitHub.
func TestGitHubLoginContributeVote(t *testing.T) {
	dir := fixture(t)
	gh := &fakeGitHub{}
	ts := newGitHubServer(t, dir, gh)
	var lg map[string]any
	code, b := ts.do("POST", "/api/github/login", map[string]any{})
	json.Unmarshal(b, &lg)
	if code != 200 || lg["user_code"] != "ABCD-1234" || lg["verification_uri"] != "https://github.com/login/device" {
		t.Fatalf("login start: %d %s", code, b)
	}
	var st map[string]any
	for i := 0; i < 200; i++ { // the poll runs in the background
		ts.get("/api/github", &st)
		if st["logged_in"] == true {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st["logged_in"] != true || st["login"] != "alice" {
		t.Fatalf("after device flow: %v", st)
	}
	if tok, _ := contrib.LoadToken(dir); tok == nil || tok.AccessToken != "tok" {
		t.Fatalf("token not stored: %+v", tok)
	}
	// contribution without consent is refused, with consent it becomes an issue by the user
	if code, _ := ts.do("POST", "/api/contribute", map[string]any{"kind": "paper-link",
		"values": map[string]string{"paper": "arxiv:2", "problem": "fc:twin", "relation": "addresses"}}); code != 400 {
		t.Fatalf("no consent: %d", code)
	}
	var res map[string]any
	code, b = ts.do("POST", "/api/contribute", map[string]any{"kind": "paper-link", "consent": true,
		"values": map[string]string{"paper": "arxiv:2612.00002", "problem": "fc:twin", "relation": "addresses", "evidence": "Theorem 1"}})
	json.Unmarshal(b, &res)
	if code != 200 || res["created"] != true || res["url"] != "https://github.com/o/r/issues/41" {
		t.Fatalf("create issue: %d %s", code, b)
	}
	body, _ := gh.issues[0]["body"].(string)
	c, ok, errs := contrib.Parse(contrib.Issue{Number: 41, Title: gh.issues[0]["title"].(string), Body: body})
	if !ok || len(errs) > 0 || c.Kind != contrib.KindLink || c.Link.Problem != "fc:twin" {
		t.Fatalf("the bot must parse the app's issue: %+v %v %v\n%s", c, ok, errs, body)
	}
	// vote up opens the vote issue and reacts; switching to down takes the 👍 back first
	code, b = ts.do("POST", "/api/vote", map[string]any{"kind": "problem", "id": "fc:twin", "vote": "up"})
	json.Unmarshal(b, &res)
	if code != 200 || res["voted"] != true || res["vote"] != "up" || res["issue"].(float64) != 42 {
		t.Fatalf("vote up: %d %s", code, b)
	}
	var pd map[string]any
	ts.get("/api/problem?id=fc:twin", &pd)
	if pd["my_vote"] != "up" {
		t.Fatalf("my_vote: %v", pd["my_vote"])
	}
	gh.calls = nil
	code, b = ts.do("POST", "/api/vote", map[string]any{"kind": "problem", "id": "fc:twin", "vote": "down"})
	if code != 200 || strings.Join(gh.calls, ",") != "DELETE /repos/o/r/issues/42/reactions/7,GET /search/issues,POST /repos/o/r/issues/42/reactions" {
		t.Fatalf("vote change: %d %s %v", code, b, gh.calls)
	}
	gh.calls = nil
	if code, _ := ts.do("POST", "/api/vote", map[string]any{"kind": "problem", "id": "fc:twin", "vote": ""}); code != 200 || len(gh.calls) != 1 {
		t.Fatalf("take vote back: %d %v", code, gh.calls)
	}
	ts.get("/api/problem?id=fc:twin", &pd)
	if pd["my_vote"] != "" {
		t.Fatalf("my_vote after removal: %v", pd["my_vote"])
	}
	// a revoked token asks for a new login
	tok, _ := contrib.LoadToken(dir)
	tok.AccessToken = "revoked"
	contrib.SaveToken(dir, tok)
	if code, b := ts.do("POST", "/api/vote", map[string]any{"kind": "problem", "id": "fc:twin", "vote": "up"}); code != 401 || !strings.Contains(string(b), "github_auth") {
		t.Fatalf("revoked token: %d %s", code, b)
	}
	ts.post("/api/github/logout", map[string]any{})
	ts.get("/api/github", &st)
	if st["logged_in"] != false {
		t.Fatalf("logout: %v", st)
	}
}

// TestVotesAndCommunityShown: vote scores and community provenance reach list rows and the problem page.
func TestVotesAndCommunityShown(t *testing.T) {
	dir := fixture(t)
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "data", "lacuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	for scorer, v := range map[string]float64{"votes": 2, "votes_up": 3, "votes_down": 1} {
		if err := store.ReplaceScores(ctx, st.DB, model.OwnerProblem, scorer, map[string]float64{"fc:twin": v}, ref); err != nil {
			t.Fatal(err)
		}
		if err := store.ReplaceScores(ctx, st.DB, model.OwnerItem, scorer, map[string]float64{"arxiv:1": v}, ref); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB.Exec(`UPDATE problems SET meta = json_set(COALESCE(meta, '{}'), '$.corrected_by', json('[12]')) WHERE id = 'erdos:1'`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	ts := newTestServer(t, dir)
	var pl struct {
		Problems []problemJSON `json:"problems"`
	}
	ts.get("/api/problems?sort=score", &pl)
	found := 0
	for _, p := range pl.Problems {
		if p.ID == "fc:twin" && p.Votes != nil && p.Votes.Up == 3 && p.Votes.Down == 1 {
			found++
		}
		if p.ID == "erdos:1" && p.Community == "corrected" {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("votes/community in the list: %+v", pl.Problems)
	}
	var it struct {
		Item itemJSON `json:"item"`
	}
	ts.get("/api/item?id=arxiv:1", &it)
	if it.Item.Votes == nil || it.Item.Votes.Up != 3 {
		t.Fatalf("item votes: %+v", it.Item.Votes)
	}
	var pd map[string]any
	ts.get("/api/problem?id=erdos:1", &pd)
	if pd["community"] != "corrected" {
		t.Fatalf("problem community: %v", pd["community"])
	}
}

type fakeBackend struct{ name string }

func (f fakeBackend) Name() string { return f.name }
func (f fakeBackend) Complete(ctx context.Context, r llm.Request) (string, error) {
	return `{"queries":["quantum gravity","black hole entropy"]}`, nil
}

// TestLLMSettingsRuntime: the UI changes the backend without a restart; UI URLs must be local.
func TestLLMSettingsRuntime(t *testing.T) {
	var built []string
	env := map[string]string{}
	ts := &testServer{t: t, now: ref.Add(time.Hour)}
	s, err := New(context.Background(), Options{
		DataDir:     fixture(t),
		LoadEncoder: func(context.Context) (Encoder, error) { return hashEncoder{}, nil },
		Static:      fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
		Now:         func() time.Time { return ts.now },
		LLM:         true,
		Getenv:      func(k string) string { return env[k] },
		NewLLMBackend: func(c llm.Config) (llm.Backend, error) {
			built = append(built, c.Spec()+"@"+c.URL)
			return fakeBackend{c.Spec()}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts.s = s
	var st llmStatus
	ts.get("/api/llm", &st)
	if st.Enabled || !st.Configurable || st.Kind != "none" {
		t.Fatalf("initial: %+v", st)
	}
	if code, b := ts.do("POST", "/api/llm", map[string]string{"spec": "openai:m", "url": "https://api.example.com/v1"}); code != 400 || !strings.Contains(string(b), "local") {
		t.Fatalf("remote URL from the UI must be refused: %d %s", code, b)
	}
	code, b := ts.do("POST", "/api/llm", map[string]string{"spec": "ollama:qwen3:4b", "url": "http://127.0.0.1:11434"})
	json.Unmarshal(b, &st)
	if code != 200 || !st.Enabled || st.Expander != "ollama:qwen3:4b" || st.SavedSpec != "ollama:qwen3:4b" {
		t.Fatalf("set: %d %s", code, b)
	}
	// the idea search uses the new backend at once
	var idea struct {
		Result struct {
			Expander string   `json:"expander"`
			Queries  []string `json:"queries"`
		} `json:"result"`
	}
	ts.get("/api/idea?q=gravity", &idea)
	if idea.Result.Expander != "ollama:qwen3:4b" || len(idea.Result.Queries) != 3 {
		t.Fatalf("idea after switch: %+v", idea.Result)
	}
	ts.post("/api/llm", map[string]string{"spec": "none"})
	ts.get("/api/idea?q=gravity", &idea)
	if idea.Result.Expander != "embeddings" {
		t.Fatalf("after switching off: %+v", idea.Result)
	}
	// the environment overrides the saved choice and is reported
	env[llm.EnvBackend] = "opencode"
	ts.post("/api/llm", map[string]string{"spec": "ollama"})
	ts.get("/api/llm", &st)
	if st.Spec != "opencode" || len(st.EnvOverride) != 1 || st.SavedSpec != "ollama" {
		t.Fatalf("env override: %+v", st)
	}
	if len(built) != 2 {
		t.Fatalf("backends built: %v", built)
	}
}

// TestIdeaConcepts: concepts from an agent are searched one by one and explain each match.
func TestIdeaConcepts(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	var res struct {
		Result struct {
			Expander string   `json:"expander"`
			Queries  []string `json:"queries"`
		} `json:"result"`
		Matches  []problemJSON `json:"matches"`
		Weak     []problemJSON `json:"weak"`
		Concepts []string      `json:"concepts"`
	}
	ts.get("/api/idea?q=warp+drive&concept=quantum+gravity&concept=twin+primes&concept=quantum+gravity", &res)
	if res.Result.Expander != "concepts" || len(res.Concepts) != 2 || len(res.Result.Queries) != 3 {
		t.Fatalf("concepts: %+v %v", res.Result, res.Concepts)
	}
	all := append(res.Matches, res.Weak...)
	why := map[string]string{}
	for _, p := range all {
		if len(p.Why) > 0 {
			why[p.ID] = p.Why[0].Concept
		}
	}
	if why["wiki:qg"] != "quantum gravity" || why["fc:twin"] != "twin primes" {
		t.Fatalf("why: %v (%+v)", why, all)
	}
}
