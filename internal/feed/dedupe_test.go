package feed

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func TestArxivIDs(t *testing.T) {
	str := map[string]string{
		"oai:arXiv.org:2612.00002v1": "2612.00002",
		"arXiv:2401.12345v3":         "2401.12345",
		"2612.00059":                 "2612.00059",
		"0704.0001":                  "0704.0001",
		"hep-th/9901001v2":           "hep-th/9901001",
		"math.AG/0101001":            "math/0101001",
	}
	for in, want := range str {
		if got, ok := ArxivIDFromString(in); !ok || got != want {
			t.Errorf("ArxivIDFromString(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "hello", "12345.6789", "see 2401.12345 for details and more text"} {
		if got, ok := ArxivIDFromString(bad); ok {
			t.Errorf("ArxivIDFromString(%q) = %q, want no match", bad, got)
		}
	}
	urls := map[string]string{
		"https://arxiv.org/abs/2612.00002":            "2612.00002",
		"http://arxiv.org/abs/2612.00002v2":           "2612.00002",
		"https://arxiv.org/pdf/2612.00002v1":          "2612.00002",
		"https://arxiv.org/pdf/2612.00002.pdf":        "2612.00002",
		"https://www.arxiv.org/html/2612.00002v1/":    "2612.00002",
		"https://export.arxiv.org/abs/hep-th/9901001": "hep-th/9901001",
		"https://huggingface.co/papers/2612.02432":    "2612.02432",
		"https://www.alphaxiv.org/abs/2612.02432v2":   "2612.02432",
	}
	for in, want := range urls {
		if got, ok := ArxivIDFromURL(in); !ok || got != want {
			t.Errorf("ArxivIDFromURL(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := ArxivIDFromURL("https://example.com/abs/2612.00002"); ok {
		t.Error("non-arXiv host matched")
	}
}

func TestCanonicalURLAndKeys(t *testing.T) {
	same := [][2]string{
		{"https://www.Example.com/post/?utm_source=hn&b=2&a=1#top", "http://example.com/post?a=1&b=2"},
		{"https://example.com:443/x/index.html", "https://example.com/x"},
		{"https://github.com/Owner/Repo", "https://github.com/owner/repo/"},
		{"https://github.com/owner/repo/tree/main", "https://github.com/owner/repo"},
		{"https://arxiv.org/pdf/2612.00002v3", "https://arxiv.org/abs/2612.00002"},
		{"https://m.example.com/a?fbclid=x", "https://example.com/a"},
	}
	for _, p := range same {
		if a, b := CanonicalURL(p[0]), CanonicalURL(p[1]); a != b {
			t.Errorf("CanonicalURL mismatch:\n %s -> %s\n %s -> %s", p[0], a, p[1], b)
		}
	}
	if CanonicalURL("https://example.com/a?id=1") == CanonicalURL("https://example.com/a?id=2") {
		t.Error("meaningful query params must be kept")
	}
	keys := map[string]string{
		"https://arxiv.org/abs/2612.00002v2":                "arxiv:2612.00002",
		"https://github.com/QuixiAI/nvdriver":               "gh:quixiai/nvdriver",
		"https://github.com/QuixiAI/nvdriver/blob/main/a/b": URLKey("https://github.com/QuixiAI/nvdriver/blob/main/a/b"),
		"https://huggingface.co/baidu/Unlimited-SVG":        "hf:model/baidu/Unlimited-SVG",
		"https://huggingface.co/papers/2612.02432":          "arxiv:2612.02432",
		"https://huggingface.co/blog/some-post":             URLKey("https://huggingface.co/blog/some-post"),
	}
	for in, want := range keys {
		if got := KeyForURL(in); got != want {
			t.Errorf("KeyForURL(%q) = %q want %q", in, got, want)
		}
	}
}

func TestTitleSimilarity(t *testing.T) {
	similar := [][2]string{
		{"Attention Is All You Need", "Attention is all you need [pdf]"},
		{"Show HN: Scaling Laws for Sparse Autoencoders in Vision Transformers", "Scaling laws for sparse autoencoders in vision transformers"},
		{"Framed quivers from compact D6-branes and their mirrors", "Framed Quivers from Compact D6-Branes and Their Mirrors (2026)"},
		{"Gödel's incompleteness theorems, formalized in Lean", "Godel's Incompleteness Theorems Formalized in Lean"},
	}
	for _, p := range similar {
		if s := TitleSimilarity(p[0], p[1]); s < TitleSimThreshold {
			t.Errorf("expected similar (%.2f): %q vs %q", s, p[0], p[1])
		}
	}
	different := [][2]string{
		{"Scaling laws for sparse autoencoders in vision transformers", "Scaling laws for dense autoencoders in language models"},
		{"Framed quivers from compact D6-branes and their mirrors", "Quivers from non-compact D4-branes"},
		{"A new bound on the Erdős unit distance problem", "A new bound on the Erdős distinct distances problem in the plane"},
	}
	for _, p := range different {
		if s := TitleSimilarity(p[0], p[1]); s >= TitleSimThreshold {
			t.Errorf("expected different (%.2f): %q vs %q", s, p[0], p[1])
		}
	}
}

func src(name, ref string) []model.SourceRef {
	return []model.SourceRef{{Source: name, Ref: ref, SeenAt: fixtureNow}}
}

func TestMergerInMemory(t *testing.T) {
	ctx := context.Background()
	m := NewMerger(nil, nil)
	add := func(it model.Item) {
		t.Helper()
		if err := m.Add(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	title := "Sparse Autoencoders Find Causal Context Features in Foundation Models"
	add(model.Item{ID: "arxiv:2612.00003", Kind: model.KindPaper, Title: title, URL: "https://arxiv.org/abs/2612.00003",
		Fields: []model.Field{model.FieldAI}, Sources: src("arxiv", "2612.00003")})
	// HF daily paper: same arXiv id.
	add(model.Item{ID: "arxiv:2612.00003", Kind: model.KindPaper, Title: title, URL: "https://arxiv.org/abs/2612.00003",
		Fields: []model.Field{model.FieldAI}, Sources: src("hf-papers", "2612.00003"), Signals: map[string]float64{"hf_upvotes": 12}})
	// HN story linking the PDF (id derived from URL).
	add(model.Item{ID: KeyForURL("https://arxiv.org/pdf/2612.00003v2"), Kind: model.KindPaper, Title: "Sparse autoencoders find causal features [pdf]",
		URL: "https://arxiv.org/pdf/2612.00003v2", Sources: src("hn", "1"), Signals: map[string]float64{"hn_points": 50}})
	// Lab blog post with the same title, different URL -> title similarity, keeps arXiv id.
	add(model.Item{ID: URLKey("https://lab.example/blog/sae"), Kind: model.KindPost, Title: title + ".",
		URL: "https://lab.example/blog/sae", Fields: []model.Field{model.FieldAI}, Sources: src("labs", "https://lab.example/blog/sae")})
	// HN story linking the lab post with tracking params -> canonical URL.
	add(model.Item{ID: URLKey("https://www.lab.example/blog/sae/?utm_source=hn"), Kind: model.KindPost, Title: "Our new interpretability work",
		URL: "https://www.lab.example/blog/sae/?utm_source=hn", Fields: []model.Field{model.FieldAI}, Sources: src("hn", "2"),
		Signals: map[string]float64{"hn_points": 80}})
	// A different paper with a near-identical title must stay separate (two strong ids).
	add(model.Item{ID: "arxiv:2612.09999", Kind: model.KindPaper, Title: title, URL: "https://arxiv.org/abs/2612.09999",
		Fields: []model.Field{model.FieldAI}, Sources: src("arxiv", "2612.09999")})

	items := byID(m.Items())
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d: %v", len(items), keysOf(items))
	}
	it := items["arxiv:2612.00003"]
	if got := it.SourceNames(); len(got) != 4 {
		t.Errorf("sources %v", got)
	}
	if len(it.Sources) != 5 {
		t.Errorf("want 5 source occurrences, got %d", len(it.Sources))
	}
	if it.Signals["hf_upvotes"] != 12 || it.Signals["hn_points"] != 80 || it.Kind != model.KindPaper || it.URL != "https://arxiv.org/abs/2612.00003" {
		t.Errorf("merged item: %+v", it)
	}
	if !contains(it.Aliases, URLKey("https://lab.example/blog/sae")) {
		t.Errorf("aliases %v", it.Aliases)
	}
	st := m.Stats
	if st.Incoming != 6 || st.Merged != 4 || st.ByTitle != 1 || st.CrossSource != 4 {
		t.Errorf("stats %+v", st)
	}
}

func TestMergerRekeysToStrongerID(t *testing.T) {
	ctx := context.Background()
	m := NewMerger(nil, nil)
	title := "Quantum error correction below the surface code threshold at scale"
	m.Add(ctx, model.Item{ID: URLKey("https://blog.example/qec"), Kind: model.KindPost, Title: title, URL: "https://blog.example/qec",
		Fields: []model.Field{model.FieldPhysics}, Sources: src("labs", "a")})
	m.Add(ctx, model.Item{ID: "arxiv:2612.01234", Kind: model.KindPaper, Title: title, URL: "https://arxiv.org/abs/2612.01234",
		Fields: []model.Field{model.FieldPhysics}, Sources: src("arxiv", "2612.01234")})
	items := m.Items()
	if len(items) != 1 || items[0].ID != "arxiv:2612.01234" || items[0].Kind != model.KindPaper {
		t.Fatalf("got %+v", items)
	}
}

func keysOf(m map[string]model.Item) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// fakeSource returns fixed items.
type fakeSource struct {
	name  string
	items []model.Item
	since []time.Time
}

func (f *fakeSource) Name() string          { return f.name }
func (f *fakeSource) Fields() []model.Field { return model.AllFields }
func (f *fakeSource) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	f.since = append(f.since, since)
	return f.items, nil
}

func TestCrawlIncrementalAcrossRuns(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	title := "Quantum error correction below the surface code threshold at scale"
	blog := &fakeSource{name: "labs", items: []model.Item{{ID: URLKey("https://blog.example/qec"), Kind: model.KindPost, Title: title,
		URL: "https://blog.example/qec", PublishedAt: fixtureNow, Fields: []model.Field{model.FieldPhysics}, Sources: src("labs", "a")}}}
	offtopic := &fakeSource{name: "hn", items: []model.Item{{ID: "arxiv:2612.07777", Kind: model.KindPaper, Title: "Unclassified",
		URL: "https://arxiv.org/abs/2612.07777", Sources: src("hn", "9"), Signals: map[string]float64{"hn_points": 3}}}}
	now := fixtureNow
	opt := CrawlOptions{Now: func() time.Time { return now }}
	sum, err := Crawl(ctx, st, []Source{blog, offtopic}, opt)
	if err != nil {
		t.Fatal(err)
	}
	if sum.New != 1 || sum.Dropped != 1 || sum.TotalItems != 1 {
		t.Fatalf("run 1: %+v", sum)
	}
	if blog.since[0] != fixtureNow.Add(-DefaultLookback) {
		t.Errorf("first since %v", blog.since[0])
	}
	// Second run a day later: the arXiv version of the blog post arrives.
	now = fixtureNow.Add(24 * time.Hour)
	arxiv := &fakeSource{name: "arxiv", items: []model.Item{{ID: "arxiv:2612.01234", Kind: model.KindPaper, Title: title,
		URL: "https://arxiv.org/abs/2612.01234", PublishedAt: now, Fields: []model.Field{model.FieldPhysics}, Sources: src("arxiv", "2612.01234")}}}
	sum, err = Crawl(ctx, st, []Source{blog, arxiv}, opt)
	if err != nil {
		t.Fatal(err)
	}
	if want := fixtureNow.Add(-fetchOverlap); blog.since[1] != want {
		t.Errorf("incremental since %v want %v", blog.since[1], want)
	}
	if sum.Merge.CrossSource != 1 || sum.Renamed != 1 || sum.TotalItems != 1 {
		t.Fatalf("run 2: %+v", sum)
	}
	it, ok, err := st.GetItem(ctx, "arxiv:2612.01234")
	if err != nil || !ok {
		t.Fatalf("merged item missing: %v", err)
	}
	if len(it.SourceNames()) != 2 || !it.PublishedAt.Equal(fixtureNow) {
		t.Errorf("merged: sources=%v published=%v", it.SourceNames(), it.PublishedAt)
	}
	if id, ok, _ := store.ResolveKey(ctx, st.DB, URLKey("https://blog.example/qec")); !ok || id != "arxiv:2612.01234" {
		t.Errorf("old key resolves to %q", id)
	}
	if n, _ := st.CountMultiSource(ctx); n != 1 {
		t.Errorf("multi-source items: %d", n)
	}
	if v, _ := st.GetMeta(ctx, "crawl.last.arxiv"); v == "" {
		t.Error("last fetch not recorded")
	}
}
