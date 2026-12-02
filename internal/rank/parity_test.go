package rank

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// paperFixture is internal/rank/testdata/paper_parity.json (pipeline/rank_fixture.py).
type paperFixture struct {
	FeatureNames []string `json:"feature_names"`
	Papers       []struct {
		ID         string   `json:"id"`
		Title      string   `json:"title"`
		Abstract   string   `json:"abstract"`
		Categories []string `json:"categories"`
		License    string   `json:"license"`
		Created    string   `json:"created"`
		Scale      float32  `json:"scale"`
		Vec        []int    `json:"vec"`
		HN         *struct {
			Points   float64 `json:"points"`
			Comments float64 `json:"comments"`
		} `json:"hn"`
		HF *struct {
			Upvotes float64 `json:"upvotes"`
			GitHub  string  `json:"github"`
		} `json:"hf"`
	} `json:"papers"`
	Expected map[string]struct {
		Features []*float64 `json:"features"`
		Score    float64    `json:"score"`
	} `json:"expected"`
	Tolerance struct {
		Features float64 `json:"features"`
		Score    float64 `json:"score"`
	} `json:"tolerance"`
}

func licenseFromURL(u string) model.License {
	for l, x := range licenseURLs {
		if x == u {
			return l
		}
	}
	if u == "" {
		return model.LicenseUnknown
	}
	return "CC-BY-NC-4.0"
}

func int8Blob(q []int, s float32) []byte {
	b := make([]byte, 5+len(q))
	b[0] = 0x01
	binary.LittleEndian.PutUint32(b[1:], math.Float32bits(s))
	for i, x := range q {
		b[5+i] = byte(int8(x))
	}
	return b
}

// loadPaperFixture stores the fixture corpus the way the crawler and lacuna link would:
// arXiv items with a primary-category tag, HN/HF sightings and signals observed 7 days after
// v1, int8 vectors.
func loadPaperFixture(t *testing.T) (*store.Store, *paperFixture) {
	t.Helper()
	b, err := os.ReadFile("testdata/paper_parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx paperFixture
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, p := range fx.Papers {
		pub, err := time.Parse("2006-01-02", p.Created)
		if err != nil {
			t.Fatal(err)
		}
		tags := append([]string{PrimaryTag + p.Categories[0]}, p.Categories...)
		srcs := []model.SourceRef{{Source: "arxiv", Ref: p.ID, SeenAt: pub}}
		sig := map[string][2]float64{}
		if p.HN != nil {
			srcs = append(srcs, model.SourceRef{Source: "hn", Ref: "hn" + p.ID, SeenAt: pub.Add(time.Hour)})
			sig["hn_points"] = [2]float64{p.HN.Points}
			sig["hn_comments"] = [2]float64{p.HN.Comments}
		}
		if p.HF != nil {
			srcs = append(srcs, model.SourceRef{Source: "hf-papers", Ref: p.ID, SeenAt: pub.Add(24 * time.Hour)})
			sig["hf_upvotes"] = [2]float64{p.HF.Upvotes}
			if p.HF.GitHub != "" {
				tags = append(tags, "has-code")
			}
		}
		it := model.Item{ID: "arxiv:" + p.ID, Kind: model.KindPaper, Title: p.Title, Summary: p.Abstract,
			URL: "https://arxiv.org/abs/" + p.ID, PublishedAt: pub, Fields: feed.ArxivFields(p.Categories), Tags: tags,
			License: licenseFromURL(p.License), Sources: srcs}
		if err := store.SaveItem(ctx, st.DB, it, it.URL, nil, pub); err != nil {
			t.Fatal(err)
		}
		for name, v := range sig {
			if _, err := st.DB.Exec(`INSERT INTO signals(item_id, name, value, observed_at) VALUES(?,?,?,?)`,
				it.ID, name, v[0], pub.Add(7*24*time.Hour).Unix()); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.SaveVector(ctx, st.DB, model.OwnerItem, it.ID, embed.DefaultModel, len(p.Vec), int8Blob(p.Vec, p.Scale)); err != nil {
			t.Fatal(err)
		}
	}
	return st, &fx
}

// TestPaperFeatureParity: features from the store (Go) == pipeline/features.py on the same
// corpus, and LightGBM scores (leaves) == Python LightGBM scores.
func TestPaperFeatureParity(t *testing.T) {
	st, fx := loadPaperFixture(t)
	ctx := context.Background()
	reg, err := DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	ps := reg[model.KindPaper].(*paperScorer)
	if got := ps.m.Names(); len(got) != len(fx.FeatureNames) {
		t.Fatalf("feature names: go %d, python %d", len(got), len(fx.FeatureNames))
	}
	for i, n := range ps.m.Names() {
		if fx.FeatureNames[i] != n {
			t.Fatalf("feature %d: go %q, python %q", i, n, fx.FeatureNames[i])
		}
	}
	items, _, err := loadItems(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := RefTime(ctx, st)
	env := &Env{Store: st, Ref: ref, VecModel: embed.DefaultModel, Logf: t.Logf}
	m, docs, err := ps.docs(ctx, env, items)
	if err != nil {
		t.Fatal(err)
	}
	checked, maxF, maxS := 0, 0.0, 0.0
	for _, d := range docs {
		want, ok := fx.Expected[d.ID[len("arxiv:"):]]
		if !ok {
			continue
		}
		checked++
		x := m.Features(d)
		for j, w := range want.Features {
			g := x[j]
			if w == nil {
				if !math.IsNaN(g) {
					t.Errorf("%s %s: go %v, python NaN", d.ID, fx.FeatureNames[j], g)
				}
				continue
			}
			diff := math.Abs(g - *w)
			maxF = math.Max(maxF, diff)
			if !(diff <= fx.Tolerance.Features) {
				t.Errorf("%s %s: go %.9g, python %.9g", d.ID, fx.FeatureNames[j], g, *w)
			}
		}
		s := m.Score(x)
		maxS = math.Max(maxS, math.Abs(s-want.Score))
		if math.Abs(s-want.Score) > fx.Tolerance.Score {
			t.Errorf("%s score: go %.9g, python %.9g", d.ID, s, want.Score)
		}
	}
	if checked != len(fx.Expected) || checked < 50 {
		t.Fatalf("checked %d of %d expected rows", checked, len(fx.Expected))
	}
	t.Logf("parity: %d papers x %d features, max |diff| features %.2g, scores %.2g", checked, len(fx.FeatureNames), maxF, maxS)
	// The full run stores the same scores as raw.
	if _, err := Run(ctx, st, Options{Registry: reg, Logf: t.Logf}); err != nil {
		t.Fatal(err)
	}
	for id, want := range fx.Expected {
		got, ok, err := st.Score(ctx, model.OwnerItem, "arxiv:"+id, ScorerRaw)
		if err != nil || !ok || math.Abs(got-want.Score) > fx.Tolerance.Score {
			t.Errorf("stored raw %s: %v %v %v, want %v", id, got, ok, err, want.Score)
		}
	}
}

// TestProblemParity: ScoreProblems == pipeline/problems.py score_all on the fixture rows.
func TestProblemParity(t *testing.T) {
	b, err := os.ReadFile("testdata/problem_parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Rows     []ProblemInput          `json:"rows"`
		Expected map[string]ProblemScore `json:"expected"`
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatal(err)
	}
	got := ScoreProblems(fx.Rows)
	if len(got) != len(fx.Expected) || len(got) < 20 {
		t.Fatalf("got %d scores, want %d", len(got), len(fx.Expected))
	}
	for id, w := range fx.Expected {
		g := got[id]
		for _, c := range [][3]any{{"score", g.Score, w.Score}, {"fame", g.Fame, w.Fame}, {"momentum", g.Momentum, w.Momentum},
			{"centrality", g.Centrality, w.Centrality}, {"tractability", g.Tractability, w.Tractability}} {
			if math.Abs(c[1].(float64)-c[2].(float64)) > 1.5e-6 {
				t.Errorf("%s %s: go %v, python %v", id, c[0], c[1], c[2])
			}
		}
	}
}
