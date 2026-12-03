package feed

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

var fixtureNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// fixtureServer serves testdata files by request path (query ignored).
func fixtureServer(t *testing.T, routes map[string]string) (Env, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "lacuna/") {
			t.Errorf("missing lacuna User-Agent on %s", r.URL)
		}
		file, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r) // includes /robots.txt -> no restrictions
			return
		}
		b, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	env := Env{HTTP: httpx.New(httpx.Options{DefaultInterval: time.Millisecond}), Now: func() time.Time { return fixtureNow }}
	return env, srv
}

// checkItems asserts invariants every source must satisfy.
func checkItems(t *testing.T, src string, items []model.Item, min int) {
	t.Helper()
	if len(items) < min {
		t.Fatalf("%s: got %d items, want >= %d", src, len(items), min)
	}
	seen := map[string]bool{}
	for _, it := range items {
		if it.ID == "" || it.Title == "" || it.URL == "" || it.Kind == "" {
			t.Errorf("%s: incomplete item %+v", src, it)
		}
		// HN stories linking an arXiv paper without field keywords take their fields from the
		// arXiv record when merged in a crawl (and are dropped otherwise).
		if len(it.Fields) == 0 && !(src == "hn" && strings.HasPrefix(it.ID, "arxiv:")) {
			t.Errorf("%s: item %s without field", src, it.ID)
		}
		if seen[it.ID] {
			t.Errorf("%s: duplicate id %s", src, it.ID)
		}
		seen[it.ID] = true
		if len(it.Sources) == 0 || it.Sources[0].Source != src {
			t.Errorf("%s: item %s has sources %+v", src, it.ID, it.Sources)
		}
	}
}

func byID(items []model.Item) map[string]model.Item {
	m := map[string]model.Item{}
	for _, it := range items {
		m[it.ID] = it
	}
	return m
}

func TestArxivFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{
		"/atom/cs.AI+cs.LG+cs.CL+cs.CV+cs.RO+stat.ML": "arxiv_ai.xml",
		"/atom/math": "arxiv_math.xml",
		"/atom/hep-th+hep-ph+gr-qc+quant-ph+cond-mat+astro-ph+physics": "arxiv_physics.xml",
	})
	a := NewArxiv(env)
	a.Base = srv.URL + "/atom/"
	items, err := a.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "arxiv", items, 15)
	m := byID(items)
	if _, ok := m["arxiv:2612.00003"]; ok {
		t.Error("biology paper (chromatin) should be excluded")
	}
	fields := map[model.Field]int{}
	cross := 0
	for _, it := range items {
		if !strings.HasPrefix(it.ID, "arxiv:") || strings.Contains(it.ID, "v1") {
			t.Errorf("bad id %s", it.ID)
		}
		if strings.HasPrefix(it.Summary, "arXiv:") {
			t.Errorf("summary prefix not stripped: %.60s", it.Summary)
		}
		for _, f := range it.Fields {
			fields[f]++
		}
		if len(it.Fields) > 1 {
			cross++
		}
		prim := 0
		for _, tag := range it.Tags {
			if tag == "replace" {
				t.Error("replacement announcement included")
			}
			if strings.HasPrefix(tag, "primary:") {
				prim++
			}
		}
		if prim != 1 {
			t.Errorf("%s: %d primary-category tags in %v", it.ID, prim, it.Tags)
		}
	}
	if fields[model.FieldAI] == 0 || fields[model.FieldMath] == 0 || fields[model.FieldPhysics] == 0 {
		t.Errorf("fields not all covered: %v", fields)
	}
	if cross == 0 {
		t.Error("expected at least one multi-field (cross-listed) paper")
	}
	if got := ArxivFields([]string{"hep-th", "math-ph", "math.MP", "cs.LG"}); len(got) != 3 {
		t.Errorf("cross-list fields: %v", got)
	}
}

func TestHFPapersFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/api/daily_papers": "hf_papers.json"})
	h := NewHFPapers(env)
	h.Base = srv.URL
	items, err := h.Fetch(context.Background(), fixtureNow.AddDate(0, 0, -1))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "hf-papers", items, 6)
	it := byID(items)["arxiv:2612.02432"]
	if it.Signals["hf_upvotes"] < 1 || it.Kind != model.KindPaper || !contains(it.Tags, "has-code") {
		t.Errorf("OpenEmbed paper: %+v", it)
	}
}

func TestHFModelsFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/api/models": "hf_models.json"})
	h := NewHFModels(env)
	h.Base = srv.URL
	items, err := h.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "hf-models", items, 10)
	it := byID(items)["hf:model/Amazon-FMR/Ergo"]
	if it.Signals["hf_likes"] < 100 || it.Signals["hf_downloads"] <= 0 || !contains(it.Tags, "text-generation") {
		t.Errorf("Ergo: %+v", it)
	}
	bio := hfModelsToItems([]hfModel{{ID: "lab/ProtGPT", Tags: []string{"biology"}}, {ID: "lab/clinical-bert"}}, fixtureNow)
	if len(bio) != 0 {
		t.Errorf("bio models not excluded: %+v", bio)
	}
}

func TestHNFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/api/v1/search_by_date": "hn.json"})
	h := NewHN(env)
	h.Base = srv.URL + "/api/v1"
	items, err := h.Fetch(context.Background(), fixtureNow.AddDate(0, 0, -1))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "hn", items, 10)
	for _, it := range items {
		lt := strings.ToLower(it.Title)
		if strings.Contains(lt, "tinygo") || strings.Contains(lt, "smokers") || strings.Contains(lt, "cancer") || strings.Contains(lt, "mono font") {
			t.Errorf("irrelevant or biology story kept: %s", it.Title)
		}
		if _, ok := it.Signals["hn_points"]; !ok {
			t.Errorf("no hn_points on %s", it.ID)
		}
	}
	found := false
	for _, it := range items {
		if it.Title == "My weekend reading list" {
			t.Errorf("unclassified non-paper research-host link kept: %s", it.ID)
		}
		if strings.Contains(it.Title, "Amazon Ergo: A fast") {
			found = true
		}
		if strings.HasPrefix(it.URL, "https://huggingface.co/baidu/") && it.ID != "hf:model/baidu/Unlimited-SVG" {
			t.Errorf("HF model link not mapped: %s", it.ID)
		}
	}
	if !found {
		t.Error("Amazon Ergo story missing")
	}
}

func TestGitHubSearchFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/search/repositories": "github_search.json"})
	g := NewGitHubSearch(env)
	g.Base = srv.URL
	g.Queries = g.Queries[:1]
	items, err := g.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "github", items, 3)
	for _, it := range items {
		if !strings.HasPrefix(it.ID, "gh:") || it.Kind != model.KindRepo {
			t.Errorf("bad repo item %+v", it)
		}
		if it.Signals["gh_star_velocity"] <= 0 || it.Signals["gh_stars"] < 15 {
			t.Errorf("signals missing on %s: %v", it.ID, it.Signals)
		}
	}
}

func TestGitHubTrendingFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/trending": "github_trending.html"})
	g := NewGitHubTrending(env)
	g.Base = srv.URL
	items, err := g.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "github-trending", items, 2)
	m := byID(items)
	mm, ok := m["gh:jingyaogong/minimind"]
	if !ok || mm.Signals["gh_stars"] <= 0 || mm.Signals["gh_stars_today"] <= 0 {
		t.Errorf("minimind missing or without signals: %+v", mm)
	}
	if _, ok := m["gh:nginx/nginx"]; ok {
		t.Error("nginx is not AI/math/physics")
	}
}

func TestQuantaFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{
		"/mathematics/feed/": "quanta_mathematics.xml", "/physics/feed/": "quanta_physics.xml",
		"/computer-science/feed/": "quanta_computer-science.xml",
	})
	q := NewQuanta(env).(*syndicationSource)
	for i := range q.feeds {
		q.feeds[i].URL = strings.Replace(q.feeds[i].URL, "https://www.quantamagazine.org", srv.URL, 1)
	}
	items, err := q.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "quanta", items, 8)
	var math, phys int
	for _, it := range items {
		if it.HasField(model.FieldMath) {
			math++
		}
		if it.HasField(model.FieldPhysics) {
			phys++
		}
		if it.Kind != model.KindArticle || !strings.HasPrefix(it.ID, "url:") {
			t.Errorf("bad article %+v", it)
		}
	}
	if math == 0 || phys == 0 {
		t.Errorf("math=%d physics=%d", math, phys)
	}
	// since filter
	late, _ := q.Fetch(context.Background(), fixtureNow.AddDate(1, 0, 0))
	if len(late) != 0 {
		t.Errorf("since filter: %d", len(late))
	}
}

func TestMathOverflowFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/2.3/questions": "mathoverflow.json"})
	m := NewMathOverflow(env)
	m.Base = srv.URL + "/2.3"
	items, err := m.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "mathoverflow", items, 8)
	it := byID(items)["mo:518359"]
	if it.Title != `What is the "right" definition of exact filtered colimits?` || it.Kind != model.KindQuestion {
		t.Errorf("question: %+v", it)
	}
	if _, ok := it.Signals["mo_views"]; !ok || it.License != model.LicenseStackExchange {
		t.Errorf("signals/license: %+v", it)
	}
}

func TestInspireFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/api/literature": "inspire.json"})
	s := NewInspire(env)
	s.Base = srv.URL + "/api"
	items, err := s.Fetch(context.Background(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, "inspire", items, 8)
	it, ok := byID(items)["arxiv:2612.00991"]
	if !ok || !it.HasField(model.FieldPhysics) || !it.HasField(model.FieldMath) || !contains(it.Aliases, "inspire:3235907") {
		t.Errorf("INSPIRE record not mapped to arXiv id: %+v", it)
	}
	if _, ok := it.Signals["citations"]; !ok {
		t.Error("citations signal missing")
	}
}

func TestLabsFixture(t *testing.T) {
	env, srv := fixtureServer(t, map[string]string{"/openai.xml": "lab_openai.xml", "/nvidia": "lab_nvidia.xml"})
	l := NewLabs(env).(*syndicationSource)
	l.feeds = []feedSpec{
		{Name: "openai", URL: srv.URL + "/openai.xml", Field: model.FieldAI},
		{Name: "nvidia-developer", URL: srv.URL + "/nvidia", Field: model.FieldAI},
		{Name: "broken", URL: srv.URL + "/missing"},
	}
	items, err := l.Fetch(context.Background(), time.Time{})
	if _, partial := err.(*PartialError); !partial {
		t.Fatalf("expected PartialError for the broken feed, got %v", err)
	}
	checkItems(t, "labs", items, 6)
	var rss, atom bool
	for _, it := range items {
		rss = rss || contains(it.Tags, "lab:openai")
		atom = atom || contains(it.Tags, "lab:nvidia-developer")
		if it.PublishedAt.IsZero() {
			t.Errorf("no date on %s", it.URL)
		}
	}
	if !rss || !atom {
		t.Errorf("rss=%v atom=%v", rss, atom)
	}
}

func TestAllSourcesUniqueNames(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range All(Env{}) {
		if seen[s.Name()] {
			t.Errorf("duplicate source name %s", s.Name())
		}
		seen[s.Name()] = true
		if len(s.Fields()) == 0 {
			t.Errorf("%s has no fields", s.Name())
		}
	}
	if len(seen) != 10 {
		t.Errorf("expected 10 sources, got %d", len(seen))
	}
	if _, err := Select(All(Env{}), "arxiv,hn"); err != nil {
		t.Error(err)
	}
	if _, err := Select(All(Env{}), "nope"); err == nil {
		t.Error("expected unknown source error")
	}
}
