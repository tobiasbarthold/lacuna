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
