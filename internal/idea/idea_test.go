package idea

import (
	"context"
	"errors"
	"testing"

	"github.com/tobiasbarthold/lacuna/internal/embed"
)

// table maps a query to fixed hits.
type table map[string][]embed.Hit

func (t table) Problems(text string, k int) []embed.Hit {
	h := t[text]
	if len(h) > k {
		h = h[:k]
	}
	return h
}

type fakeExpander struct {
	subs []string
	err  error
}

func (f fakeExpander) Name() string { return "fake" }
func (f fakeExpander) Expand(ctx context.Context, idea string) ([]string, error) {
	return f.subs, f.err
}

func TestEmbeddingFallbackLabelsWeakHits(t *testing.T) {
	s := Searcher{Problems: table{"warp drive": {{ID: "a", Score: 0.31}, {ID: "b", Score: 0.26}}}}
	r := s.Search(context.Background(), " warp drive ", 10)
	if r.Expander != "embeddings" || len(r.Matches) != 0 || len(r.Weak) != 2 || r.Weak[0].Strength != Weak || r.Best != 0.31 {
		t.Fatalf("%+v", r)
	}
}

func TestExpanderMergesSubQueries(t *testing.T) {
	s := Searcher{
		Problems: table{
			"warp drive":             {{ID: "a", Score: 0.31}},
			"negative energy":        {{ID: "c", Score: 0.71}, {ID: "a", Score: 0.55}},
			"exotic matter geodesic": {{ID: "d", Score: 0.52}},
		},
		Expander: fakeExpander{subs: []string{"negative energy", "Warp Drive", "", "exotic matter geodesic"}},
	}
	r := s.Search(context.Background(), "warp drive", 10)
	if r.Expander != "fake" || len(r.Queries) != 3 { // duplicate of the idea and empty sub-queries dropped
		t.Fatalf("queries: %+v", r.Queries)
	}
	want := []Hit{{ID: "c", Score: 0.71, Strength: Strong, Query: "negative energy"}, {ID: "a", Score: 0.55, Strength: Match, Query: "negative energy"},
		{ID: "d", Score: 0.52, Strength: Match, Query: "exotic matter geodesic"}}
	if len(r.Matches) != len(want) {
		t.Fatalf("matches: %+v", r.Matches)
	}
	for i := range want {
		if r.Matches[i] != want[i] {
			t.Fatalf("match %d: %+v, want %+v", i, r.Matches[i], want[i])
		}
	}
	if len(r.Weak) != 0 {
		t.Fatalf("weak hits with enough matches: %+v", r.Weak)
	}
}

func TestExpanderErrorFallsBack(t *testing.T) {
	s := Searcher{Problems: table{"x": {{ID: "a", Score: 0.8}}}, Expander: fakeExpander{err: errors.New("ollama: connection refused")}}
	r := s.Search(context.Background(), "x", 5)
	if r.Expander != "embeddings" || r.ExpandErr == "" || len(r.Matches) != 1 || r.Matches[0].Strength != Strong {
		t.Fatalf("%+v", r)
	}
	if r := s.Search(context.Background(), "  ", 5); len(r.Matches) != 0 || r.Matches == nil {
		t.Fatalf("empty idea: %+v", r)
	}
}

type simTable struct {
	table
	sims map[string]float32
}

func (s simTable) Similarity(text string, ids []string) []float32 {
	out := make([]float32, len(ids))
	for i, id := range ids {
		out[i] = s.sims[text+"|"+id]
	}
	return out
}

type lexTable map[string][]string

func (l lexTable) ProblemIDs(_ context.Context, q string, k int) ([]string, error) {
	ids := l[q]
	if len(ids) > k {
		ids = ids[:k]
	}
	return ids, nil
}

func TestHybridFusesTextAndEmbeddings(t *testing.T) {
	s := Searcher{
		Problems: simTable{
			table: table{"warp drive": {{ID: "gene", Score: 0.31}, {ID: "x", Score: 0.30}}},
			sims:  map[string]float32{"warp drive|ctc": 0.42},
		},
		Lexical: lexTable{"warp drive": {"ctc", "x"}},
	}
	hits, res := s.Rank(context.Background(), "warp drive", 10)
	if res.Expander != "embeddings" || len(hits) != 3 {
		t.Fatalf("%+v %+v", hits, res)
	}
	// x is found by both rankings, so it beats the embedding-only top hit
	if hits[0].ID != "x" || hits[0].Score != 0.30 {
		t.Fatalf("fused order: %+v", hits)
	}
	for _, h := range hits {
		if h.ID == "ctc" && (h.Score != 0.42 || h.Strength != Weak) {
			t.Fatalf("lexical-only hit not scored by cosine: %+v", h)
		}
	}
	r := s.Search(context.Background(), "warp drive", 10)
	if len(r.Matches) != 0 || len(r.Weak) != 3 || r.Best != 0.42 {
		t.Fatalf("search: %+v", r)
	}
}

func TestORQuery(t *testing.T) {
	for in, want := range map[string]string{
		"The Alcubierre warp-drive, and why?": `"alcubierre" OR "warp-drive"`,
		"x^3 + y^3 + z^3 cubes":               `"cubes"`,
		"what is it":                          ``,
	} {
		if got := ORQuery(in); got != want {
			t.Errorf("ORQuery(%q) = %q, want %q", in, got, want)
		}
	}
}
