package rank

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func TestHelpers(t *testing.T) {
	if got := ArxivCats([]string{"cross-list", "cs.CL", "cs.LG", "has-code", "math.OC", "primary:eess.SP", "hf-daily"}); !reflect.DeepEqual(got, []string{"eess.SP", "cs.CL", "cs.LG", "math.OC"}) {
		t.Errorf("ArxivCats with primary tag: %v", got)
	}
	if got := ArxivCats([]string{"hep-th", "gr-qc", "math", "reinforcement learning", "quant-ph"}); !reflect.DeepEqual(got, []string{"hep-th", "gr-qc", "quant-ph"}) {
		t.Errorf("ArxivCats without primary tag: %v", got)
	}
	d := PaperDoc{Cats: []string{"eess.SP", "cs.LG"}}
	if d.PrimaryField() != model.FieldAI {
		t.Errorf("primary field of eess.SP+cs.LG: %v", d.PrimaryField())
	}
	d = PaperDoc{Cats: []string{"math-ph", "quant-ph"}}
	if d.PrimaryField() != model.FieldMath {
		t.Errorf("primary field of math-ph: %v", d.PrimaryField())
	}
	ser := []obs{{at: 100, value: 1}, {at: 200, value: 5}, {at: 100 + 9*day, value: 50}}
	if o, _ := valueAt(ser, 0, 7); o.value != 5 {
		t.Errorf("valueAt within window: %v", o)
	}
	if o, _ := valueAt(ser[2:], 0, 7); o.value != 50 {
		t.Errorf("valueAt only later: %v", o)
	}
	if v := ageNormalise(10, day/2, 1); v != 20 {
		t.Errorf("ageNormalise half T: %v", v)
	}
	if v := ageNormalise(10, 0, 1); v != 40 {
		t.Errorf("ageNormalise floor T/4: %v", v)
	}
	if v := ageNormalise(10, 3*day, 1); v != 10 {
		t.Errorf("ageNormalise mature: %v", v)
	}
	if q := quantile([]float64{1, 2, 3, 4, 5}, 0.99); math.Abs(q-4.96) > 1e-12 {
		t.Errorf("quantile: %v", q)
	}
	for in, want := range map[string]float64{"hard": 0.3, "Very Hard": 0.1, "": 0.5, "37": 0.63, "120": 0, "-5": 1, "nan": 0.5, "x": 0.5} {
		if got := DifficultyScore(in); math.Abs(got-want) > 1e-12 {
			t.Errorf("DifficultyScore(%q) = %v, want %v", in, got, want)
		}
	}
	meta := map[string]any{"wiki_article": "Riemann hypothesis", "wikipedia": []any{
		"https://en.wikipedia.org/wiki/Sunflower_(mathematics", "https://en.wikipedia.org/wiki/Agrawal%27s_conjecture#x",
		"https://de.wikipedia.org/wiki/Foo", "https://en.wikipedia.org/wiki/Riemann_hypothesis"}}
	if got := WikiTitles(meta); !reflect.DeepEqual(got, []string{"Agrawal's_conjecture", "Riemann_hypothesis", "Sunflower_(mathematics)"}) {
		t.Errorf("WikiTitles: %v", got)
	}
	if TopScore(0.99, 0) <= TopScore(0.9, 0) || math.Abs(TopScore(0.9, 3*day)-TopScore(0.9, 0)/2) > 1e-9 {
		t.Error("TopScore: tail emphasis / half-life")
	}
}

// fixtureDB builds a small mixed DB: papers (the parity corpus), repos, models, posts,
// questions, an article and problems with edges, PageRank and Wikipedia meta.
func fixtureDB(t *testing.T) (*store.Store, int64) {
	st, _ := loadPaperFixture(t)
	ctx := context.Background()
	ref, err := RefTime(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(ref, 0).UTC()
	add := func(it model.Item, sig map[string]float64, at time.Time) {
		t.Helper()
		if len(it.Sources) == 0 {
			it.Sources = []model.SourceRef{{Source: string(it.Kind) + "-src", Ref: it.ID, SeenAt: at}}
		}
		if err := store.SaveItem(ctx, st.DB, it, it.URL, nil, at); err != nil {
			t.Fatal(err)
		}
		for k, v := range sig {
			if _, err := st.DB.Exec(`INSERT INTO signals(item_id, name, value, observed_at) VALUES(?,?,?,?)`, it.ID, k, v, at.Unix()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 30; i++ {
		pub := now.Add(-time.Duration(i%10) * 24 * time.Hour)
		add(model.Item{ID: fmt.Sprintf("gh:o/r%d", i), Kind: model.KindRepo, Title: fmt.Sprintf("repo %d", i), PublishedAt: pub,
			Fields: []model.Field{model.FieldAI}}, map[string]float64{"gh_stars": float64(10 * i), "gh_star_velocity": float64(i)}, now)
		add(model.Item{ID: fmt.Sprintf("hf:model/m%d", i), Kind: model.KindModel, Title: fmt.Sprintf("model %d", i), PublishedAt: pub,
			Fields: []model.Field{model.FieldAI}}, map[string]float64{"hf_likes": float64(i), "hf_downloads": float64(100 * i), "hf_trending": float64(i % 7)}, now)
		add(model.Item{ID: fmt.Sprintf("url:p%d", i), Kind: model.KindPost, Title: fmt.Sprintf("post %d", i), PublishedAt: pub,
			Fields: []model.Field{model.FieldPhysics}}, map[string]float64{"hn_points": float64(3 * i), "hn_comments": float64(i)}, now)
		add(model.Item{ID: fmt.Sprintf("mo:%d", i), Kind: model.KindQuestion, Title: fmt.Sprintf("question %d", i), PublishedAt: pub,
			Fields: []model.Field{model.FieldMath}}, map[string]float64{"mo_score": float64(i % 9), "mo_views": float64(50 * i)}, now)
	}
	// An old repo that is trending now: its feed date is when it was first seen.
	add(model.Item{ID: "gh:old/trending", Kind: model.KindRepo, Title: "old trending repo", PublishedAt: now.AddDate(-3, 0, 0),
		Fields: []model.Field{model.FieldAI}}, map[string]float64{"gh_stars": 50000, "gh_stars_today": 900}, now)
	add(model.Item{ID: "url:a1", Kind: model.KindArticle, Title: "an article", PublishedAt: now, Fields: []model.Field{model.FieldMath}}, nil, now)
	ps := []model.Problem{
		{ID: "wiki:L#a", Title: "Famous one", Status: model.StatusOpen, Fields: []model.Field{model.FieldMath}, Source: "wikipedia",
			Meta: map[string]any{"wiki_article": "Famous_conjecture", "wiki_pageviews_90d": 30000.0}},
		{ID: "erdos:1", Title: "Erdős 1", Status: model.StatusOpen, Fields: []model.Field{model.FieldMath}, Source: "erdosproblems", PrizeUSD: 500,
			Difficulty: "65", Meta: map[string]any{"wikipedia": []any{"https://en.wikipedia.org/wiki/Happy_ending_problem"}}},
		{ID: "fc:X.y", Title: "Lean one", Status: model.StatusPartial, Fields: []model.Field{model.FieldMath}, Source: "formal-conjectures", LeanName: "X.y"},
		{ID: "lts:9", Title: "Solved one", Status: model.StatusSolved, Fields: []model.Field{model.FieldPhysics}, Source: "lefttosolve"},
	}
	if _, err := store.SaveProblems(ctx, st.DB, ps, now); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceScores(ctx, st.DB, model.OwnerProblem, "pagerank", map[string]float64{"wiki:L#a": 0.4, "erdos:1": 0.3, "fc:X.y": 0.2, "lts:9": 0.1}, now); err != nil {
		t.Fatal(err)
	}
	// A recent paper addresses the Lean problem; an old one does not count for momentum.
	var recent, old string
	if err := st.DB.QueryRow(`SELECT id FROM items WHERE kind='paper' ORDER BY published_at DESC, id LIMIT 1`).Scan(&recent); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRow(`SELECT id FROM items WHERE kind='paper' ORDER BY published_at, id LIMIT 1`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	for _, e := range []model.Edge{{Src: recent, Dst: "fc:X.y", Type: model.EdgeAddresses, Weight: 0.8, Origin: model.OriginEmbed},
		{Src: old, Dst: "fc:X.y", Type: model.EdgeAddresses, Weight: 0.8, Origin: model.OriginEmbed},
		{Src: recent, Dst: "erdos:1", Type: model.EdgeMentions, Weight: 0.5, Origin: model.OriginEmbed}} {
		if err := store.SaveEdge(ctx, st.DB, e, now); err != nil {
			t.Fatal(err)
		}
	}
	return st, ref
}

func dumpScores(t *testing.T, st *store.Store) map[string]float64 {
	t.Helper()
	rows, err := st.DB.Query(`SELECT owner_kind, owner_id, scorer, value FROM scores ORDER BY 1, 2, 3`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var k, id, s string
		var v float64
		if err := rows.Scan(&k, &id, &s, &v); err != nil {
			t.Fatal(err)
		}
		out[k+"|"+id+"|"+s] = v
	}
	return out
}

func TestRunEndToEnd(t *testing.T) {
	st, ref := fixtureDB(t)
	ctx := context.Background()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if strings.Contains(r.URL.Path, "Happy_ending_problem") {
			http.NotFound(w, r)
			return
		}
		if !strings.Contains(r.URL.Path, "/Famous_conjecture/daily/") {
			t.Errorf("unexpected pageviews path %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"items":[{"views":40000},{"views":2000}]}`)
	}))
	defer srv.Close()
	pv := &Pageviews{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), Base: srv.URL + "/pv/",
		Now: func() time.Time { return time.Unix(ref, 0) }}
	stats, err := Run(ctx, st, Options{Pageviews: pv, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 || stats.WikiProblems != 2 || stats.PageviewsTitles != 2 {
		t.Errorf("pageviews: %d requests, stats %+v", hits.Load(), stats)
	}
	js, _ := json.Marshal(stats)
	t.Logf("stats: %s", js)
	var nItems int
	st.DB.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&nItems)
	sc := dumpScores(t, st)
	count := map[string]int{}
	for k, v := range sc {
		parts := strings.Split(k, "|")
		count[parts[0]+"|"+parts[2]]++
		if parts[0] == "item" && parts[2] == ScorerImpact && !(v > 0 && v < 1) {
			t.Errorf("impact out of (0,1): %s = %v", k, v)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Errorf("non-finite score %s", k)
		}
	}
	for _, s := range []string{ScorerRaw, ScorerImpact} {
		if count["item|"+s] != nItems {
			t.Errorf("item scorer %s: %d of %d items", s, count["item|"+s], nItems)
		}
	}
	// Top is stored only for items of the last TopMaxAgeDays days.
	if n := count["item|"+ScorerTop]; n == 0 || n >= nItems {
		t.Errorf("item scorer top: %d of %d items (want only recent ones)", n, nItems)
	}
	for _, s := range []string{ScorerProblem, ScorerFame, ScorerMomentum, ScorerCentrality, ScorerTractability} {
		if count["problem|"+s] != 4 {
			t.Errorf("problem scorer %s: %d", s, count["problem|"+s])
		}
	}
	// Ordering sanity within kinds and the problem components.
	if sc["item|gh:o/r29|raw"] <= sc["item|gh:o/r1|raw"] || sc["item|url:p29|impact"] <= sc["item|url:p1|impact"] {
		t.Error("more stars / points must rank higher")
	}
	if sc["item|gh:old/trending|top"] < sc["item|gh:o/r1|top"] {
		t.Error("an old repo trending now must not be decayed by its creation date")
	}
	if pv := sc["problem|wiki:L#a|pageviews_30d"]; pv != 42000 {
		t.Errorf("pageviews_30d = %v (want the fetched 30-day sum)", pv)
	}
	if pv := sc["problem|erdos:1|pageviews_30d"]; pv != 0 {
		t.Errorf("404 article pageviews = %v", pv)
	}
	if sc["problem|lts:9|problem_score"] != 0 || sc["problem|fc:X.y|momentum_90d"] != 1 || sc["problem|erdos:1|momentum_90d"] != 0 {
		t.Errorf("solved / momentum: %v %v %v", sc["problem|lts:9|problem_score"], sc["problem|fc:X.y|momentum_90d"], sc["problem|erdos:1|momentum_90d"])
	}
	if sc["problem|wiki:L#a|centrality"] != 1 || sc["problem|wiki:L#a|fame"] <= sc["problem|fc:X.y|fame"] {
		t.Error("centrality / fame components")
	}
	if want := 0.4 + 0.3/3 + 0.3*0.5; math.Abs(sc["problem|fc:X.y|tractability"]-want) > 1e-6 {
		t.Errorf("tractability of a partial Lean problem: %v want %v", sc["problem|fc:X.y|tractability"], want)
	}
	var meta string
	st.DB.QueryRow(`SELECT value FROM meta WHERE key = 'rank.scorer.paper'`).Scan(&meta)
	if !strings.HasPrefix(meta, "lgbm:paper/") {
		t.Errorf("meta rank.scorer.paper = %q", meta)
	}

	// Incremental second run (offline): only papers of the last RescoreDays days are rescored,
	// and nothing changes.
	stats2, err := Run(ctx, st, Options{Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if r := stats2.Kinds[model.KindPaper].Rescored; r == 0 || r >= stats.Kinds[model.KindPaper].Rescored {
		t.Errorf("incremental rescored %d papers (first run %d)", r, stats.Kinds[model.KindPaper].Rescored)
	}
	if sc2 := dumpScores(t, st); !reflect.DeepEqual(sc, sc2) {
		for k, v := range sc {
			if sc2[k] != v {
				t.Errorf("score changed on rerun: %s %v -> %v", k, v, sc2[k])
				break
			}
		}
	}
	// --full gives the same scores as the incremental run.
	if _, err := Run(ctx, st, Options{Full: true}); err != nil {
		t.Fatal(err)
	}
	if sc3 := dumpScores(t, st); !reflect.DeepEqual(sc, sc3) {
		t.Error("full run differs from incremental run")
	}
}

// TestDeterministic: two independent DBs with the same content get identical scores.
func TestDeterministic(t *testing.T) {
	ctx := context.Background()
	var dumps []map[string]float64
	for i := 0; i < 2; i++ {
		st, _ := fixtureDB(t)
		if _, err := Run(ctx, st, Options{Workers: 1 + 3*i}); err != nil {
			t.Fatal(err)
		}
		dumps = append(dumps, dumpScores(t, st))
	}
	if !reflect.DeepEqual(dumps[0], dumps[1]) {
		t.Fatal("same DB content, different scores")
	}
}

// TestKindModelDropIn: a per-kind LightGBM model in the KindSpec format (testdata/kinds/repo,
// made by pipeline/rank_fixture.py) predicts like Python and replaces the signals formula.
func TestKindModelDropIn(t *testing.T) {
	ms, err := LoadKindModels(os.DirFS("testdata"), "kinds")
	if err != nil {
		t.Fatal(err)
	}
	km, ok := ms[model.KindRepo].(*KindModel)
	if !ok || !strings.HasPrefix(km.Name(), "lgbm:repo/") {
		t.Fatalf("repo model not loaded: %v", ms)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "kind_parity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Rows   [][]*float64 `json:"rows"`
		Scores []float64    `json:"scores"`
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	for i, r := range fx.Rows {
		x := make([]float64, len(r))
		for j, v := range r {
			x[j] = math.NaN()
			if v != nil {
				x[j] = *v
			}
		}
		if got := km.m.PredictSingle(x, 0); math.Abs(got-fx.Scores[i]) > 1e-9 {
			t.Errorf("row %d: go %v python %v", i, got, fx.Scores[i])
		}
	}
	// Feature extraction from an item: gh_stars 120 observed 2 days after creation (7-day
	// feature, age-normalised), 3 days old at ref, 2 sources.
	created := int64(1_000_000 * day)
	it := &itemRow{ID: "gh:a/b", Kind: model.KindRepo, Published: created, FirstSeen: created,
		Sources: []srcSeen{{"github", created}, {"hn", created}},
		Signals: map[string][]obs{"gh_stars": {{at: created + 2*day, value: 120}, {at: created + 9*day, value: 999}}}}
	x := km.Features(it, created+3*day)
	if want := math.Log1p(120 / (2.0 / 7)); math.Abs(x[0]-want) > 1e-12 || x[1] != 3 || x[2] != 2 {
		t.Errorf("features %v (want stars %v, age 3, sources 2)", x, want)
	}
	reg, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	reg[model.KindRepo] = km
	st, _ := fixtureDB(t)
	stats, err := Run(context.Background(), st, Options{Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	if s := stats.Kinds[model.KindRepo].Scorer; s != km.Name() {
		t.Errorf("repo scorer %q", s)
	}
}

// BenchmarkPaperFeatures measures feature extraction against a steady-state corpus
// (90 days x 1,000 same-field papers/day, 256-d int8): one op = one paper.
func BenchmarkPaperFeatures(b *testing.B) {
	m, err := NewPaperModel()
	if err != nil {
		b.Fatal(err)
	}
	rnd := uint64(1)
	vec := func() ([]int8, float32) {
		q := make([]int8, 256)
		for i := range q {
			rnd = rnd*6364136223846793005 + 1442695040888963407
			q[i] = int8(rnd >> 57)
		}
		return q, 1.0 / (127 * 16)
	}
	for d := int64(0); d < 90; d++ {
		for i := 0; i < 1000; i++ {
			q, s := vec()
			m.AddCorpus(20000+d, []model.Field{model.FieldAI}, q, s)
		}
	}
	m.Freeze()
	q, s := vec()
	doc := &PaperDoc{ID: "x", Day: 20090, Fields: []model.Field{model.FieldAI}, Cats: []string{"cs.LG"}, Title: "t", Summary: "s", Vec: q, Scale: s}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Score(m.Features(doc))
	}
}
