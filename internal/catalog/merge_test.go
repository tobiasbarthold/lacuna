package catalog

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func rec(id, source, title string, f ...model.Field) model.Problem {
	if len(f) == 0 {
		f = []model.Field{model.FieldMath}
	}
	return model.Problem{ID: id, Source: source, Title: title, Fields: f, Status: model.StatusOpen,
		SourceURL: "https://example.org/" + id, License: model.LicenseApache2, Attribution: source}
}

func TestSameTitle(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"Rudin's conjecture.", "Rudin's conjecture", true},
		{"Hodge conjecture", "The Hodge conjecture", false}, // different normalized text, too short for fuzzy
		{"Erdős Problem 20", "Erdos Problem 20", true},
		{"Erdős Problem 20", "Erdős Problem 200", false},
		{"Birch and Swinnerton-Dyer conjecture", "Birch and Swinnerton–Dyer conjecture", true},
		{"Inscribed square problem", "Inscribed rectangle problem", false},
		{"Graceful tree conjecture", "Graceful tree conjectures", true},
		{"Unit", "Unit", false},
	}
	for _, c := range cases {
		if got := SameTitle(c.a, c.b); got != c.want {
			t.Errorf("SameTitle(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestMerge(t *testing.T) {
	ltsE := rec("lts:Erdos20.erdos_20", "lefttosolve", "Erdős Problem 20")
	ltsE.LeanName = "Erdos20.erdos_20"
	ltsE.Statement, ltsE.License = "lts excerpt", model.LicenseApache2
	ltsE.Difficulty = "79"
	fcE := rec("fc:Erdos20.erdos_20", "formal-conjectures", "Erdős Problem 20")
	fcE.LeanName = "Erdos20.erdos_20"
	fcE.Statement = "Is it true that f(n,k) < c_k^n?"
	fcE.SetMeta("wikipedia", []string{"https://en.wikipedia.org/wiki/Sunflower_(mathematics)"})
	fcVar := rec("fc:Erdos20.erdos_20.variants.erdos_rado_bound", "formal-conjectures", "Erdős Problem 20 (variants.erdos_rado_bound)")
	fcVar.LeanName = "Erdos20.erdos_20.variants.erdos_rado_bound"
	fcVar.Status = model.StatusSolved
	er := rec("erdos:20", "erdosproblems", "Erdős Problem 20")
	er.SetMeta("erdos", 20.0) // as decoded from stored JSON
	er.Prize, er.PrizeUSD = "$1000", 1000
	er.Status = model.StatusSolved
	wk := rec("wiki:L#Sunflower_(mathematics)", "wikipedia", "Sunflower conjecture")
	wk.SetMeta("wiki_article", "Sunflower_(mathematics)")
	wk.SetMeta("wiki_pageviews_90d", 1234.0)
	wk.License = model.LicenseCCBYSA
	hodgeW := rec("wiki:L#Hodge_conjecture", "wikipedia", "Hodge conjecture")
	hodgeW.SetMeta("wiki_article", "Hodge_conjecture")
	hodgeL := rec("lts:wp-hodge-conjecture", "lefttosolve", "Hodge conjecture.")
	hodgeL2 := rec("lts:mo-1", "lefttosolve", "Hodge conjecture") // same source: never merged with hodgeL
	opgL := rec("lts:opg-x", "lefttosolve", "Some garden problem")
	opgL.SetMeta("upstream_url", "http://www.openproblemgarden.org/op/some_garden_problem")
	opgO := rec("opg:some_garden_problem", "openproblemgarden", "Some garden problem (v2)")
	opgO.License = model.LicenseLinkOnly
	bio := rec("lts:aist-bio", "lefttosolve", "Protein question")
	bio.Fields = nil
	e200 := rec("erdos:200", "erdosproblems", "Erdős Problem 200")
	e200.SetMeta("erdos", 200)
	paper := rec("paper:2612.00001#q1", PaperQuestionsName, "Hodge conjecture", model.FieldAI)

	ps, st := Merge([]model.Problem{ltsE, fcE, fcVar, er, wk, hodgeW, hodgeL, hodgeL2, opgL, opgO, bio, e200, paper})
	m := byID(ps)
	if st.Records != 13 || st.Dropped != 1 {
		t.Errorf("stats: %+v", st)
	}
	p := m["erdos:20"]
	if len(p.Refs) != 4 || p.Title != "Sunflower conjecture" || p.Statement != fcE.Statement || p.License != model.LicenseApache2 {
		t.Fatalf("erdos 20 cluster: %+v", p)
	}
	if p.Status != model.StatusSolved || p.PrizeUSD != 1000 || p.LeanName != "Erdos20.erdos_20" || p.Difficulty != "79" {
		t.Errorf("merged attributes: %+v", p)
	}
	if p.Meta["wiki_pageviews_90d"] != 1234.0 || strings.Join(p.Aliases, ",") != "fc:Erdos20.erdos_20,lts:Erdos20.erdos_20,wiki:L#Sunflower_(mathematics)" {
		t.Errorf("meta/aliases: %v %v", p.Meta, p.Aliases)
	}
	if _, ok := m["fc:Erdos20.erdos_20.variants.erdos_rado_bound"]; !ok {
		t.Error("variant must stay separate")
	}
	h := m["wiki:L#Hodge_conjecture"]
	if len(h.Refs) != 2 {
		t.Errorf("hodge title merge (only one lefttosolve record may join): %+v", h.Refs)
	}
	if _, ok := m["paper:2612.00001#q1"]; !ok {
		t.Error("paper questions are not title-merged")
	}
	if g := m["lts:opg-x"]; len(g.Refs) != 2 || g.Title != "Some garden problem" {
		t.Errorf("opg slug merge: %+v", g)
	}
	if _, ok := m["erdos:200"]; !ok || st.ByKey["erdos"] != 1 || st.ByKey["lean"] != 1 || st.ByKey["opg"] != 1 {
		t.Errorf("by key: %v", st.ByKey)
	}
	if st.Problems != len(ps) || st.Merged != 12-len(ps) {
		t.Errorf("counts: %+v (problems %d)", st, len(ps))
	}
}

type fakeLLM struct {
	resp   string
	err    error
	prompt string
}

func (f *fakeLLM) Complete(_ context.Context, prompt string) (string, error) {
	f.prompt = prompt
	return f.resp, f.err
}

func TestExtractors(t *testing.T) {
	it := model.Item{ID: "arxiv:2612.00042", Kind: model.KindPaper, Title: "Scaling laws for sparse transformers",
		Fields: []model.Field{model.FieldAI}, Tags: []string{"cs.LG"},
		Summary: "We study scaling laws, e.g. for sparse models. Our results hold for 1B parameters. " +
			"Whether these laws extend beyond the compute-optimal frontier remains an open question. " +
			"We conjecture that the exponent is universal across modalities. " +
			"It is unknown whether the same holds for mixture-of-experts models. Short."}
	qs, err := HeuristicExtractor{}.Extract(context.Background(), it)
	if err != nil || len(qs) != 3 || qs[0].Kind != "open-problem" || qs[1].Kind != "conjecture" || qs[2].Kind != "unknown" {
		t.Fatalf("heuristic: %+v %v", qs, err)
	}
	llm := &fakeLLM{resp: "Sure:\n[{\"question\": \"Does the scaling exponent stay universal across modalities?\", \"kind\": \"conjecture\"}, {\"question\": \"x\"}]"}
	qs, err = LLMExtractor{LLM: llm}.Extract(context.Background(), it)
	if err != nil || len(qs) != 1 || qs[0].Kind != "conjecture" || !strings.Contains(llm.prompt, "Scaling laws for sparse transformers") {
		t.Fatalf("llm: %+v %v", qs, err)
	}
	fb := FallbackExtractor{Primary: LLMExtractor{LLM: &fakeLLM{err: errors.New("backend down")}}, Fallback: HeuristicExtractor{Max: 1}}
	qs, err = fb.Extract(context.Background(), it)
	if err != nil || len(qs) != 1 || fb.Name() != "llm+heuristic" {
		t.Fatalf("fallback: %+v %v", qs, err)
	}
	if _, err := (LLMExtractor{}).Extract(context.Background(), it); err == nil {
		t.Error("llm extractor without backend must fail")
	}

	math := it
	math.ID, math.Fields = "arxiv:2612.00043", []model.Field{model.FieldMath}
	repo := it
	repo.ID, repo.Kind = "gh:a/b", model.KindRepo
	src := NewPaperQuestions(func(context.Context) ([]model.Item, error) { return []model.Item{it, math, repo}, nil }, nil)
	recs, err := src.Fetch(context.Background())
	if err != nil || len(recs) != 3 {
		t.Fatalf("paper questions: %d %v", len(recs), err)
	}
	r := recs[1]
	if r.ID != "paper:2612.00042#q2" || r.License != model.LicenseCC0 || r.SourceURL != "https://arxiv.org/abs/2612.00042" ||
		r.Fields[0] != model.FieldAI || r.Meta["paper_id"] != "arxiv:2612.00042" || !strings.Contains(r.Attribution, "CC0") {
		t.Errorf("record: %+v", r)
	}
}

// fakeSource returns fixed records or an error.
type fakeSource struct {
	name     string
	snapshot bool
	recs     []model.Problem
	err      error
}

func (f *fakeSource) Name() string                                   { return f.name }
func (f *fakeSource) Snapshot() bool                                 { return f.snapshot }
func (f *fakeSource) Fetch(context.Context) ([]model.Problem, error) { return f.recs, f.err }

func TestCrawl(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lean := rec("lts:A.a", "lefttosolve", "Alpha conjecture")
	lean.LeanName = "A.a"
	other := rec("lts:mo-1", "lefttosolve", "Some MathOverflow question about groups")
	fcA := rec("fc:A.a", "formal-conjectures", "Alpha conjecture")
	fcA.LeanName = "A.a"
	fcA.Statement = "Is alpha true?"
	w := rec("wiki:P#Beta", "wikipedia", "Beta problem", model.FieldPhysics)
	w.SetMeta("wiki_article", "Beta")
	w.SetMeta("wiki_pageviews_90d", 500.0)
	lts := &fakeSource{name: "lefttosolve", snapshot: true, recs: []model.Problem{lean, other}}
	fc := &fakeSource{name: "formal-conjectures", snapshot: true, recs: []model.Problem{fcA}}
	wiki := &fakeSource{name: "wikipedia", snapshot: true, recs: []model.Problem{w}}
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	sum, err := Crawl(ctx, st, []Source{lts, fc, wiki}, CrawlOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if sum.TotalProblems != 3 || sum.Merge.Merged != 1 || sum.Fields["math"] != 2 || sum.Fields["physics"] != 1 || sum.Write.New != 3 {
		t.Fatalf("summary: %+v", sum)
	}
	p, ok, err := st.GetProblem(ctx, "lts:A.a") // alias resolves to the canonical problem
	if err != nil || !ok || p.ID != "fc:A.a" || len(p.Refs) != 2 || p.Statement != "Is alpha true?" || len(p.Aliases) != 1 {
		t.Fatalf("get via alias: %+v %v %v", p, ok, err)
	}
	var views float64
	if err := st.DB.QueryRow(`SELECT value FROM signals WHERE item_id = 'wiki:P#Beta' AND name = 'wiki_pageviews_90d'`).Scan(&views); err != nil || views != 500 {
		t.Errorf("pageview signal: %v %v", views, err)
	}
	if hits, err := st.SearchProblems(ctx, "alpha", 5); err != nil || len(hits) != 1 {
		t.Errorf("fts: %v %v", hits, err)
	}

	// second crawl: lefttosolve fails (its records stay), formal-conjectures drops its record,
	// wikipedia and lts:mo-1 unchanged (rows untouched).
	lts.recs, lts.err = nil, errors.New("down")
	fc.recs = nil
	now = now.Add(24 * time.Hour)
	sum, err = Crawl(ctx, st, []Source{lts, fc, wiki}, CrawlOptions{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if sum.TotalProblems != 3 || sum.Write.Unchanged != 2 || sum.Write.Removed != 1 || sum.Write.New != 1 {
		t.Fatalf("second summary: %+v", sum.Write)
	}
	for _, s := range sum.Sources {
		if s.Name == "lefttosolve" && (s.Err == "" || s.Stored != 2) || s.Name == "formal-conjectures" && (s.Removed != 1 || s.Stored != 0) {
			t.Errorf("source result: %+v", s)
		}
	}
	if p, ok, _ := st.GetProblem(ctx, "lts:A.a"); !ok || p.ID != "lts:A.a" || len(p.Refs) != 1 {
		t.Errorf("after fc removal lts:A.a is canonical again: %+v", p)
	}
	if _, ok, _ := st.GetProblem(ctx, "fc:A.a"); ok {
		t.Error("fc:A.a no longer exists")
	}

	// incremental source: records accumulate
	pq := &fakeSource{name: PaperQuestionsName, recs: []model.Problem{rec("paper:1#q1", PaperQuestionsName, "q1", model.FieldAI)}}
	if _, err := Crawl(ctx, st, []Source{pq}, CrawlOptions{}); err != nil {
		t.Fatal(err)
	}
	pq.recs = []model.Problem{rec("paper:2#q1", PaperQuestionsName, "q2", model.FieldAI)}
	sum, err = Crawl(ctx, st, []Source{pq}, CrawlOptions{})
	if err != nil || sum.TotalProblems != 5 || sum.Fields["ai"] != 2 {
		t.Fatalf("incremental: %+v %v", sum, err)
	}
}
