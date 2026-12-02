package server

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// hashEncoder is a deterministic bag-of-words encoder (no model file, no network).
type hashEncoder struct{}

func (hashEncoder) Encode(text string) []float32 {
	v := make([]float32, vecDim)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:()")
		if len(w) < 3 {
			continue
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%vecDim] += 1
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	if n > 0 {
		for i := range v {
			v[i] /= float32(math.Sqrt(n))
		}
	}
	return v
}

var ref = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// fixture writes a small snapshot DB and returns the data dir.
func fixture(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "data", "lacuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	enc := hashEncoder{}
	items := []struct {
		it  model.Item
		age time.Duration
		top float64
		imp float64
	}{
		{model.Item{ID: "arxiv:1", Kind: model.KindPaper, Title: "Sparse attention for long context transformers", Summary: "We study sparse attention.",
			URL: "https://arxiv.org/abs/1", Fields: []model.Field{model.FieldAI}, Tags: []string{"cs.LG", "primary:cs.LG"}}, 2 * time.Hour, 3.0, 0.99},
		{model.Item{ID: "arxiv:2", Kind: model.KindPaper, Title: "Twin prime gaps via sieve methods", Summary: "Bounded gaps between primes $p_n$.",
			URL: "https://arxiv.org/abs/2", Fields: []model.Field{model.FieldAI, model.FieldMath}, Tags: []string{"cs.LG", "math.NT", "primary:math.NT"}}, 5 * time.Hour, 2.0, 0.95},
		{model.Item{ID: "gh:o/r", Kind: model.KindRepo, Title: "o/r: transformers training library", URL: "https://github.com/o/r",
			Fields: []model.Field{model.FieldAI}, Tags: []string{"lang:python"}}, 3 * 24 * time.Hour, 1.0, 0.6},
		{model.Item{ID: "arxiv:3", Kind: model.KindPaper, Title: "Quantum gravity and black hole entropy", Summary: "Holography.",
			Fields: []model.Field{model.FieldPhysics}, Tags: []string{"hep-th", "primary:hep-th"}}, 40 * 24 * time.Hour, 0.5, 0.7},
	}
	for _, x := range items {
		it := x.it
		it.PublishedAt = ref.Add(-x.age)
		it.Sources = []model.SourceRef{{Source: "arxiv", Ref: it.ID, SeenAt: ref}}
		if err := store.SaveItem(ctx, st.DB, it, it.URL, nil, ref); err != nil {
			t.Fatal(err)
		}
		for scorer, v := range map[string]float64{"top": x.top, "impact": x.imp} {
			if _, err := st.DB.Exec(`INSERT INTO scores(owner_kind, owner_id, scorer, value, computed_at) VALUES('item', ?, ?, ?, ?)`,
				it.ID, scorer, v, ref.Unix()); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.SaveVector(ctx, st.DB, model.OwnerItem, it.ID, embed.DefaultModel, vecDim, embed.EncodeInt8(enc.Encode(it.Title+". "+it.Summary))); err != nil {
			t.Fatal(err)
		}
	}
	probs := []model.Problem{
		{ID: "fc:twin", Title: "Twin prime conjecture", Statement: "There are infinitely many twin primes $p, p+2$.", Fields: []model.Field{model.FieldMath},
			Status: model.StatusOpen, Source: "formal-conjectures", SourceURL: "https://example.org/twin", License: model.LicenseApache2, Attribution: "FC authors", LeanName: "TwinPrimes.twin"},
		{ID: "erdos:1", Title: "Erdős prime gaps problem", Statement: "Prime gaps grow.", Fields: []model.Field{model.FieldMath},
			Status: model.StatusOpen, Source: "erdosproblems", PrizeUSD: 500, Prize: "$500"},
		{ID: "wiki:qg", Title: "Quantum gravity", Statement: "Reconcile quantum mechanics with gravity.", Fields: []model.Field{model.FieldPhysics},
			Status: model.StatusOpen, Source: "wikipedia", License: model.LicenseCCBYSA},
		{ID: "lts:solved", Title: "A solved prime problem", Fields: []model.Field{model.FieldMath}, Status: model.StatusSolved, Source: "lefttosolve"},
	}
	if _, err := store.SaveProblems(ctx, st.DB, probs, ref); err != nil {
		t.Fatal(err)
	}
	scores := map[string][]float64{ // problem_score, fame, momentum, centrality, tractability
		"fc:twin": {0.5, 0.9, 0.2, 0.8, 0.6}, "erdos:1": {0.3, 0.1, 0.9, 0.5, 0.4}, "wiki:qg": {0.4, 0.95, 0.5, 0.2, 0.1}, "lts:solved": {0, 0, 0, 0, 0},
	}
	names := []string{"problem_score", "fame", "momentum", "centrality", "tractability"}
	for i, n := range names {
		vals := map[string]float64{}
		for id, s := range scores {
			vals[id] = s[i]
		}
		if err := store.ReplaceScores(ctx, st.DB, model.OwnerProblem, n, vals, ref); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range probs {
		if err := store.SaveVector(ctx, st.DB, model.OwnerProblem, p.ID, embed.DefaultModel, vecDim, embed.EncodeInt8(enc.Encode(p.Title+". "+p.Statement))); err != nil {
			t.Fatal(err)
		}
	}
	edges := []model.Edge{
		{Src: "arxiv:2", Dst: "fc:twin", Type: model.EdgeAddresses, Weight: 0.8, Origin: model.OriginEmbed},
		{Src: "arxiv:2", Dst: "erdos:1", Type: model.EdgeMentions, Weight: 1, Origin: model.OriginCitation},
		{Src: "arxiv:3", Dst: "wiki:qg", Type: model.EdgeMentions, Weight: 0.7, Origin: model.OriginEmbed},
		{Src: "gh:o/r", Dst: "fc:twin", Type: model.EdgeMentions, Weight: 0.71, Origin: model.OriginEmbed}, // weak: never "new"
		{Src: "fc:twin", Dst: "erdos:1", Type: model.EdgeRelated, Weight: 0.75, Origin: model.OriginEmbed},
	}
	for _, e := range edges {
		if err := store.SaveEdge(ctx, st.DB, e, ref); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type testServer struct {
	t   *testing.T
	s   *Server
	now time.Time
}

func newTestServer(t *testing.T, dir string) *testServer {
	t.Helper()
	ts := &testServer{t: t, now: ref.Add(time.Hour)}
	s, err := New(context.Background(), Options{
		DataDir:     dir,
		LoadEncoder: func(context.Context) (Encoder, error) { return hashEncoder{}, nil },
		Static:      fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>Lacuna</title>")}},
		Now:         func() time.Time { return ts.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ts.s = s
	return ts
}

func (ts *testServer) do(method, path string, body any) (int, []byte) {
	ts.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:7878"+path, r)
	req.Header.Set(ClientHeader, "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	ts.s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func (ts *testServer) get(path string, out any) {
	ts.t.Helper()
	code, b := ts.do("GET", path, nil)
	if code != 200 {
		ts.t.Fatalf("GET %s: %d %s", path, code, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			ts.t.Fatalf("GET %s: %v: %s", path, err, b)
		}
	}
}

func (ts *testServer) post(path string, body any) {
	ts.t.Helper()
	if code, b := ts.do("POST", path, body); code != 200 {
		ts.t.Fatalf("POST %s: %d %s", path, code, b)
	}
}

type feedResp struct {
	Items []itemJSON `json:"items"`
	Total int        `json:"total"`
	Next  int        `json:"next_offset"`
	Tags  []tagCount `json:"tags"`
}

func ids(items []itemJSON) string {
	var s []string
	for _, it := range items {
		s = append(s, it.ID)
	}
	return strings.Join(s, ",")
}

func TestNoData(t *testing.T) {
	ts := newTestServer(t, t.TempDir())
	var st map[string]any
	ts.get("/api/status", &st)
	if st["has_data"] != false {
		t.Fatalf("status: %v", st)
	}
	code, b := ts.do("GET", "/api/feed", nil)
	if code != http.StatusServiceUnavailable || !strings.Contains(string(b), `"no_data"`) || !strings.Contains(string(b), "lacuna update") {
		t.Fatalf("feed without data: %d %s", code, b)
	}
	if code, _ := ts.do("GET", "/api/problems", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("problems without data: %d", code)
	}
	var wl map[string][]watchJSON
	ts.get("/api/watchlist", &wl) // an empty watchlist needs no snapshot
	if code, b := ts.do("GET", "/", nil); code != 200 || !strings.Contains(string(b), "<title>Lacuna") {
		t.Fatalf("index: %d %s", code, b)
	}
	if code, _ := ts.do("GET", "/api/nope", nil); code != 404 {
		t.Fatalf("unknown endpoint: %d", code)
	}
}

func TestFeed(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	var f feedResp
	ts.get("/api/feed", &f)
	if got := ids(f.Items); got != "arxiv:1,arxiv:2,gh:o/r,arxiv:3" {
		t.Fatalf("top order: %s", got)
	}
	for _, it := range f.Items {
		for _, tag := range it.Tags {
			if strings.HasPrefix(tag, "primary:") {
				t.Fatalf("primary tag leaked: %v", it.Tags)
			}
		}
	}
	// Primary field: arxiv:2 is cross-listed to AI but its primary category is math.NT.
	ts.get("/api/feed?field=math", &f)
	if got := ids(f.Items); got != "arxiv:2" {
		t.Fatalf("math feed: %s", got)
	}
	ts.get("/api/feed?field=ai", &f)
	if got := ids(f.Items); got != "arxiv:1,gh:o/r" {
		t.Fatalf("ai feed: %s", got)
	}
	ts.get("/api/feed?view=new&period=day", &f)
	if got := ids(f.Items); got != "arxiv:1,arxiv:2" {
		t.Fatalf("new/day: %s", got)
	}
	ts.get("/api/feed?tag=cs.LG", &f)
	if f.Total != 2 {
		t.Fatalf("tag filter: %s", ids(f.Items))
	}
	ts.get("/api/feed?kind=repo", &f)
	if got := ids(f.Items); got != "gh:o/r" {
		t.Fatalf("kind filter: %s", got)
	}
	ts.get("/api/feed?limit=3", &f)
	if len(f.Items) != 3 || f.Next != 3 {
		t.Fatalf("paging: %d items next %d", len(f.Items), f.Next)
	}
	ts.get("/api/feed?limit=3&offset=3", &f)
	if ids(f.Items) != "arxiv:3" || f.Next != -1 {
		t.Fatalf("page 2: %s next %d", ids(f.Items), f.Next)
	}
	// Hidden items leave the feed; starred ones are marked.
	ts.post("/api/feedback", map[string]string{"kind": "item", "id": "arxiv:1", "action": "hide"})
	ts.post("/api/feedback", map[string]string{"kind": "item", "id": "arxiv:2", "action": "star"})
	ts.get("/api/feed", &f)
	if got := ids(f.Items); got != "arxiv:2,gh:o/r,arxiv:3" || f.Items[0].Feedback != "star" {
		t.Fatalf("after hide: %s %q", got, f.Items[0].Feedback)
	}
	var item struct {
		Item     itemJSON         `json:"item"`
		Problems []map[string]any `json:"problems"`
	}
	ts.get("/api/item?id="+url.QueryEscape("arxiv:2"), &item)
	if item.Item.Field != model.FieldMath || len(item.Problems) != 2 || item.Problems[0]["origin"] != "citation" {
		t.Fatalf("item detail: %+v %v", item.Item, item.Problems)
	}
	if code, _ := ts.do("GET", "/api/item?id=nope", nil); code != 404 {
		t.Fatalf("missing item: %d", code)
	}
}

type problemsResp struct {
	Problems []problemJSON `json:"problems"`
	Total    int           `json:"total"`
}

func pids(ps []problemJSON) string {
	var s []string
	for _, p := range ps {
		s = append(s, p.ID)
	}
	return strings.Join(s, ",")
}

func TestProblems(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	cases := map[string]string{
		"":                           "fc:twin,wiki:qg,erdos:1",
		"?sort=fame":                 "wiki:qg,fc:twin,erdos:1",
		"?sort=momentum":             "erdos:1,wiki:qg,fc:twin",
		"?sort=tractability":         "fc:twin,erdos:1,wiki:qg",
		"?sort=prize":                "erdos:1",
		"?field=physics":             "wiki:qg",
		"?source=erdosproblems":      "erdos:1",
		"?status=solved":             "lts:solved",
		"?status=any&field=math":     "fc:twin,erdos:1,lts:solved",
		"?lean=1":                    "fc:twin",
		"?sort=bogus&field=physics":  "wiki:qg",
		"?sort=centrality&limit=1":   "fc:twin",
		"?sort=centrality&offset=10": "",
	}
	for q, want := range cases {
		var r problemsResp
		ts.get("/api/problems"+q, &r)
		if got := pids(r.Problems); got != want {
			t.Errorf("problems%s = %s, want %s", q, got, want)
		}
	}
}

func TestProblemPageWatchNotesExport(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	type page struct {
		Problem    model.Problem   `json:"problem"`
		Watched    bool            `json:"watched"`
		Movement   []movementJSON  `json:"movement"`
		Neighbours []neighbourJSON `json:"neighbours"`
		Notes      []noteJSON      `json:"notes"`
		Rank       int             `json:"rank"`
	}
	var p page
	ts.get("/api/problem?id="+url.QueryEscape("fc:twin"), &p)
	if p.Problem.Title != "Twin prime conjecture" || p.Watched || p.Rank != 1 || len(p.Neighbours) != 1 || p.Neighbours[0].ID != "erdos:1" {
		t.Fatalf("problem page: %+v", p)
	}
	if len(p.Movement) == 0 || p.Movement[0].ID != "arxiv:2" || p.Movement[0].New {
		t.Fatalf("movement: %+v", p.Movement)
	}
	// Watch: added before the items were seen? No – added now, so nothing is new yet.
	ts.post("/api/watchlist", map[string]any{"id": "fc:twin", "watch": true})
	ts.get("/api/problem?id=fc:twin", &p)
	if !p.Watched || p.Movement[0].New {
		t.Fatalf("watched: %+v", p.Movement)
	}
	// Pretend the last visit was before the crawl: the linked paper is new.
	if _, err := ts.s.user.DB.Exec(`UPDATE watchlist SET added_at = ?, last_seen_at = ?`, ref.Add(-48*time.Hour).Unix(), ref.Add(-48*time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	ts.get("/api/problem?id=fc:twin", &p)
	if !p.Movement[0].New {
		t.Fatalf("expected new paper: %+v", p.Movement)
	}
	// A plain embedding mention is listed but not flagged new (review I4).
	if len(p.Movement) < 2 || p.Movement[1].ID != "gh:o/r" || p.Movement[1].Type != "mentions" || p.Movement[1].New {
		t.Fatalf("weak mention flagged new or missing: %+v", p.Movement)
	}
	var wl struct {
		Watchlist []watchJSON `json:"watchlist"`
	}
	ts.get("/api/watchlist", &wl)
	if len(wl.Watchlist) != 1 || wl.Watchlist[0].NewCount != 1 || wl.Watchlist[0].Latest[0].ID != "arxiv:2" {
		t.Fatalf("watchlist: %+v", wl)
	}
	var st map[string]any
	ts.get("/api/status", &st)
	if st["watch_new"] != float64(1) || st["watchlist"] != float64(1) {
		t.Fatalf("status: %v", st)
	}
	ts.post("/api/watchlist/seen", map[string]string{"id": "fc:twin"})
	ts.get("/api/watchlist", &wl)
	if wl.Watchlist[0].NewCount != 0 {
		t.Fatalf("after seen: %+v", wl.Watchlist[0])
	}

	// Notes.
	ts.post("/api/notes", map[string]string{"problem": "fc:twin", "body": "Try the Maynard sieve."})
	ts.get("/api/problem?id=fc:twin", &p)
	if len(p.Notes) != 1 {
		t.Fatalf("notes: %+v", p.Notes)
	}
	ts.post("/api/notes", map[string]any{"id": p.Notes[0].ID, "body": "Try the Maynard–Tao sieve."})
	if code, _ := ts.do("POST", "/api/notes", map[string]any{"id": 999, "body": "x"}); code != 404 {
		t.Fatalf("update missing note: %d", code)
	}

	// Export.
	code, md := ts.do("GET", "/api/export?format=md", nil)
	for _, want := range []string{"# Lacuna context pack", "## Twin prime conjecture", "Maynard–Tao", "Erdős prime gaps problem", "Twin prime gaps via sieve methods", "Apache-2.0"} {
		if code != 200 || !strings.Contains(string(md), want) {
			t.Fatalf("markdown pack lacks %q:\n%s", want, md)
		}
	}
	var pack ContextPack
	ts.get("/api/export?format=json&id=fc:twin", &pack)
	if len(pack.Problems) != 1 || len(pack.Problems[0].Neighbours) != 1 || len(pack.Problems[0].RecentPapers) != 2 || len(pack.Problems[0].Notes) != 1 {
		t.Fatalf("json pack: %+v", pack)
	}
	ts.post("/api/notes/delete", map[string]any{"id": p.Notes[0].ID})
	ts.post("/api/watchlist", map[string]any{"id": "fc:twin", "watch": false})
	ts.get("/api/watchlist", &wl)
	if len(wl.Watchlist) != 0 {
		t.Fatalf("unwatch: %+v", wl)
	}

	// Graph.
	var g struct {
		Nodes []graphNode `json:"nodes"`
		Edges []any       `json:"edges"`
	}
	ts.get("/api/graph?id=erdos:1", &g)
	if len(g.Nodes) != 2 || len(g.Edges) != 1 || g.Nodes[0].ID != "erdos:1" || g.Nodes[1].Depth != 1 {
		t.Fatalf("graph: %+v", g)
	}
	if code, _ := ts.do("GET", "/api/problem?id=nope", nil); code != 404 {
		t.Fatalf("missing problem: %d", code)
	}
}

func TestSearchIdeaForYou(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	var s struct {
		Items    []itemJSON    `json:"items"`
		Problems []problemJSON `json:"problems"`
		Semantic semantic      `json:"semantic"`
	}
	ts.get("/api/search?q=twin+prime", &s)
	if pids(s.Problems) != "fc:twin" || ids(s.Items) != "arxiv:2" {
		t.Fatalf("keyword search: %s / %s", pids(s.Problems), ids(s.Items))
	}
	if len(s.Semantic.Problems) == 0 || s.Semantic.Problems[0].ID != "fc:twin" || s.Semantic.Problems[0].Match == nil {
		t.Fatalf("semantic search: %+v", s.Semantic)
	}
	ts.get(`/api/search?q=`+url.QueryEscape(`"unbalanced (quote AND`), &s) // FTS syntax must not break

	var idea struct {
		Matches []problemJSON `json:"matches"`
		Weak    []problemJSON `json:"weak"`
		Result  struct {
			Expander string `json:"expander"`
		} `json:"result"`
	}
	ts.get("/api/idea?q="+url.QueryEscape("Quantum gravity"), &idea)
	if len(idea.Matches) == 0 || idea.Matches[0].ID != "wiki:qg" || idea.Result.Expander != "embeddings" {
		t.Fatalf("idea match: %+v", idea)
	}
	ts.get("/api/idea?q="+url.QueryEscape("Alcubierre warp drive"), &idea)
	if len(idea.Matches) != 0 || len(idea.Weak) == 0 || idea.Weak[0].Match.Strength != "weak" {
		t.Fatalf("idea without a match must return labelled weak hits: %+v", idea)
	}

	var fy struct {
		Items         []itemJSON `json:"items"`
		NeedsFeedback bool       `json:"needs_feedback"`
	}
	ts.get("/api/foryou", &fy)
	if !fy.NeedsFeedback {
		t.Fatalf("for you without feedback: %+v", fy)
	}
	ts.post("/api/feedback", map[string]string{"kind": "item", "id": "arxiv:1", "action": "star"})
	fy.NeedsFeedback = false
	ts.get("/api/foryou", &fy)
	if fy.NeedsFeedback || len(fy.Items) == 0 || fy.Items[0].ID != "gh:o/r" || !strings.Contains(fy.Items[0].Why, "Sparse attention") {
		t.Fatalf("for you: %+v", fy.Items)
	}
	for _, it := range fy.Items {
		if it.ID == "arxiv:1" || it.ID == "arxiv:3" { // starred, older than 30 days
			t.Fatalf("for you must skip starred and old items: %s", ids(fy.Items))
		}
	}
}

func TestPrefsAndSecurity(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	ts.post("/api/prefs", map[string]string{"theme": "light"})
	var p map[string]string
	ts.get("/api/prefs", &p)
	if p["theme"] != "light" {
		t.Fatalf("prefs: %v", p)
	}
	req := httptest.NewRequest("GET", "http://evil.example:7878/api/status", nil)
	rec := httptest.NewRecorder()
	ts.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "http://127.0.0.1:7878/api/prefs", strings.NewReader(`{"theme":"dark"}`))
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	ts.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden { // a cross-site form cannot set the client header
		t.Fatalf("form post: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "http://127.0.0.1:7878/api/prefs", strings.NewReader(`{"theme":"dark"}`))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set(ClientHeader, "1")
	rec = httptest.NewRecorder()
	ts.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain post: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "http://127.0.0.1:7878/api/prefs", strings.NewReader(`{"theme":"dark"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(ClientHeader, "1")
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	ts.s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin post: %d", rec.Code)
	}
	if code, _ := ts.do("POST", "/api/feedback", map[string]string{"id": "x", "action": "love"}); code != 400 {
		t.Fatalf("bad action: %d", code)
	}
	// M3: only UI pref keys; the LLM choice goes through /api/llm
	if code, _ := ts.do("POST", "/api/prefs", map[string]string{"llm_url": "http://evil.example"}); code != 400 {
		t.Fatalf("pref llm_url accepted: %d", code)
	}
}

// TestCrossSiteGET checks M1: GET endpoints with side effects cannot be triggered by other sites.
func TestCrossSiteGET(t *testing.T) {
	ts := newTestServer(t, fixture(t))
	get := func(path string, hdr map[string]string) int {
		req := httptest.NewRequest("GET", "http://127.0.0.1:7878"+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		ts.s.ServeHTTP(rec, req)
		return rec.Code
	}
	cases := []struct {
		path string
		hdr  map[string]string
		want int
	}{
		{"/api/idea?q=warp", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},                   // <img src> from a website
		{"/api/idea?q=warp", map[string]string{"Sec-Fetch-Site": "same-site", ClientHeader: "1"}, 403}, // another localhost port
		{"/api/idea?q=warp", nil, 403}, // old browser, no header
		{"/api/idea?q=warp", map[string]string{"Sec-Fetch-Site": "same-origin", ClientHeader: "1"}, 200}, // the UI
		{"/api/export?format=md", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200},               // download link
		{"/api/export?format=md", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"/api/status", nil, 200},
		{"/", map[string]string{"Sec-Fetch-Site": "cross-site"}, 200}, // static UI files are not API calls
	}
	for _, c := range cases {
		if got := get(c.path, c.hdr); got != c.want {
			t.Errorf("GET %s %v: %d, want %d", c.path, c.hdr, got, c.want)
		}
	}
}

func TestReloadOnSnapshotChange(t *testing.T) {
	dir := fixture(t)
	ts := newTestServer(t, dir)
	var f feedResp
	ts.get("/api/feed", &f)
	if f.Total != 4 {
		t.Fatalf("total %d", f.Total)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "data", "lacuna.db"))
	if err != nil {
		t.Fatal(err)
	}
	it := model.Item{ID: "arxiv:9", Kind: model.KindPaper, Title: "New", Fields: []model.Field{model.FieldAI}, PublishedAt: ref}
	if err := store.SaveItem(ctx, st.DB, it, "", nil, ref); err != nil {
		t.Fatal(err)
	}
	st.Close()
	now := time.Now()
	tick := func(d time.Duration) {
		ts.s.mu.Lock()
		now = now.Add(d)
		ts.s.clock = func() time.Time { return now }
		ts.s.mu.Unlock()
	}
	tick(4 * time.Second)
	ts.get("/api/feed", &f)
	main := fileSig(filepath.Join(dir, "data", "lacuna.db")).main
	ts.s.mu.Lock()
	mainChanged := main != ts.s.snap.sig.main
	ts.s.mu.Unlock()
	if !mainChanged && f.Total != 4 {
		// only the WAL changed (another connection is open): the reload waits for a quiet WAL
		t.Fatalf("WAL change reloaded immediately: total %d", f.Total)
	}
	tick(walQuiet + time.Second)
	ts.get("/api/feed", &f)
	if f.Total != 5 {
		t.Fatalf("after snapshot change: total %d", f.Total)
	}
}
