// Package idea maps a free-text research idea ("Alcubierre warp drive") to open problems.
//
// The core path needs no LLM: the idea (and any sub-queries) are embedded with the same
// static encoder as the catalog and matched against the problem vectors (link.Search).
// An optional Expander (package F: Ollama, OpenAI-compatible, opencode CLI) turns the idea
// into sub-queries / concepts first; every sub-query is searched and hits are merged.
//
// Static cosines are compressed (docs/embeddings.md §4, §7): a best hit below
// MatchThreshold means "nothing in the catalog is about this", so such hits are returned
// separately as Weak and must be labelled as such by callers (UI, MCP) instead of being
// presented as matches.
package idea

import (
	"context"
	"sort"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/embed"
)

// Expander turns an idea into sub-queries or concepts that are each searched separately.
// Implementations must be safe for concurrent use and return quickly on ctx cancellation.
type Expander interface {
	// Name identifies the backend in results, e.g. "ollama:qwen3:4b".
	Name() string
	// Expand returns up to a handful of short search queries for idea (without idea itself).
	Expand(ctx context.Context, idea string) ([]string, error)
}

// Thresholds on the cosine similarity of the int8 static embeddings.
const (
	// MatchThreshold: below this the hit is treated as "no match" (docs/embeddings.md §7).
	MatchThreshold float32 = 0.5
	// StrongThreshold equals link.DefaultMinMention, the cosine of a stored item→problem link.
	StrongThreshold float32 = 0.65
)

// Strength labels of a match.
const (
	Strong = "strong" // cos >= StrongThreshold
	Match  = "match"  // MatchThreshold <= cos < StrongThreshold
	Weak   = "weak"   // cos < MatchThreshold: probably unrelated
)

// ProblemSearcher is satisfied by *link.Search.
type ProblemSearcher interface {
	Problems(text string, k int) []embed.Hit
}

// Similarity is optionally implemented by a ProblemSearcher: the cosine of text against the
// given problems (0 for unknown ids). Hybrid search uses it to score problems found only by text.
type Similarity interface {
	Similarity(text string, ids []string) []float32
}

// Lexical is a full-text problem search (FTS5/BM25), best first.
type Lexical interface {
	ProblemIDs(ctx context.Context, query string, k int) ([]string, error)
}

// Hit is one problem matched to the idea.
type Hit struct {
	ID       string  `json:"id"`
	Score    float32 `json:"score"`
	Strength string  `json:"strength"`
	Query    string  `json:"query"` // the (sub-)query that matched best
}

// Result of an idea search.
type Result struct {
	Idea      string   `json:"idea"`
	Queries   []string `json:"queries"`           // idea first, then the expander's sub-queries
	Expander  string   `json:"expander"`          // "embeddings" when no expander ran
	ExpandErr string   `json:"expand_error"`      // non-empty when the expander failed (fallback used)
	Matches   []Hit    `json:"matches"`           // cos >= MatchThreshold, best first
	Weak      []Hit    `json:"weak"`              // best hits below the threshold (labelled, never empty-page)
	Best      float32  `json:"best"`              // best cosine overall
	Indexed   int      `json:"indexed,omitempty"` // problems searched
}

// Searcher runs idea searches. Expander and Lexical may be nil.
//
// Without Lexical, hits are merged by their best cosine over the idea and its sub-queries
// (embeddings only). With Lexical (hybrid), every query contributes an embedding ranking and
// a full-text (BM25) ranking, merged by reciprocal rank fusion; problems found only by text
// are scored with their cosine (Similarity) so labels stay comparable. docs/llm.md has the
// eval numbers behind the weights.
type Searcher struct {
	Problems ProblemSearcher
	Expander Expander
	Lexical  Lexical
	Indexed  int
	// MaxSubQueries caps the sub-queries (default MaxQueries; caller-given concepts may use more).
	MaxSubQueries int
}

// MaxQueries caps the expander's sub-queries.
const MaxQueries = 6

// Fusion parameters (tuned on internal/idea/testdata/eval.json, docs/llm.md).
const (
	fusionK      = 60   // RRF constant
	candidates   = 50   // per query and ranking
	lexWeight    = 1.0  // weight of a BM25 ranking relative to the embedding ranking of the same query
	subWeight    = 1.0  // weight of an expander sub-query relative to the idea itself
	cosineWeight = 0.05 // re-rank: fused score + cosineWeight * best cosine
)

// queries returns the idea plus the expander's sub-queries (deduplicated).
func (s *Searcher) queries(ctx context.Context, text string, res *Result) []string {
	queries := []string{text}
	if s.Expander == nil {
		return queries
	}
	subs, err := s.Expander.Expand(ctx, text)
	if err != nil {
		res.ExpandErr = err.Error()
		return queries
	}
	res.Expander = s.Expander.Name()
	limit := MaxQueries
	if s.MaxSubQueries > 0 {
		limit = s.MaxSubQueries
	}
	seen := map[string]bool{strings.ToLower(text): true}
	for _, q := range subs {
		q = strings.TrimSpace(q)
		if q == "" || seen[strings.ToLower(q)] {
			continue
		}
		seen[strings.ToLower(q)] = true
		queries = append(queries, q)
		if len(queries) > limit {
			break
		}
	}
	return queries
}

// Search returns up to k matches and, when fewer than minMatches matched, up to weakK weak hits.
func (s *Searcher) Search(ctx context.Context, text string, k int) Result {
	text = strings.TrimSpace(text)
	res := Result{Idea: text, Expander: "embeddings", Indexed: s.Indexed, Matches: []Hit{}, Weak: []Hit{}}
	if text == "" || s.Problems == nil || k <= 0 {
		return res
	}
	queries := s.queries(ctx, text, &res)
	res.Queries = queries
	all := s.rank(ctx, queries, k)
	for _, h := range all {
		if h.Score > res.Best {
			res.Best = h.Score
		}
	}
	const minMatches, weakK = 3, 8
	for _, h := range all {
		if h.Strength != Weak {
			if len(res.Matches) < k {
				res.Matches = append(res.Matches, h)
			}
		} else if len(res.Matches) < minMatches && len(res.Weak) < weakK {
			res.Weak = append(res.Weak, h)
		}
	}
	return res
}

// Rank returns the ranked hits for idea (all strengths, best first) and the queries used.
// It is what Search shows, before the split into matches and weak hits (used by the eval).
func (s *Searcher) Rank(ctx context.Context, text string, k int) ([]Hit, Result) {
	text = strings.TrimSpace(text)
	res := Result{Idea: text, Expander: "embeddings"}
	if text == "" || s.Problems == nil || k <= 0 {
		return nil, res
	}
	res.Queries = s.queries(ctx, text, &res)
	return s.rank(ctx, res.Queries, k), res
}

func (s *Searcher) rank(ctx context.Context, queries []string, k int) []Hit {
	if s.Lexical == nil {
		return s.rankEmbeddings(queries, k)
	}
	type cand struct {
		fused float64
		hit   Hit
	}
	cands := map[string]*cand{}
	get := func(id string) *cand {
		c := cands[id]
		if c == nil {
			c = &cand{hit: Hit{ID: id, Score: -1}}
			cands[id] = c
		}
		return c
	}
	n := max(k+10, candidates)
	for qi, q := range queries {
		w := 1.0
		if qi > 0 {
			w = subWeight
		}
		for r, h := range s.Problems.Problems(q, n) {
			c := get(h.ID)
			c.fused += w / float64(fusionK+r+1)
			if h.Score > c.hit.Score {
				c.hit.Score, c.hit.Query = h.Score, q
			}
		}
		ids, err := s.Lexical.ProblemIDs(ctx, q, n)
		if err != nil {
			continue
		}
		var missing []string
		for r, id := range ids {
			c := get(id)
			c.fused += lexWeight * w / float64(fusionK+r+1)
			if c.hit.Score < 0 {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			if sim, ok := s.Problems.(Similarity); ok {
				for _, qq := range queries {
					for i, sc := range sim.Similarity(qq, missing) {
						if c := cands[missing[i]]; sc > c.hit.Score {
							c.hit.Score, c.hit.Query = sc, qq
						}
					}
				}
			}
		}
	}
	all := make([]*cand, 0, len(cands))
	for _, c := range cands {
		if c.hit.Score < 0 {
			c.hit.Score = 0
			c.hit.Query = queries[0]
		}
		c.hit.Strength = Label(c.hit.Score)
		c.fused += cosineWeight * float64(c.hit.Score)
		all = append(all, c)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].fused != all[j].fused {
			return all[i].fused > all[j].fused
		}
		return all[i].hit.ID < all[j].hit.ID
	})
	out := make([]Hit, 0, len(all))
	for _, c := range all {
		out = append(out, c.hit)
	}
	return out
}

// rankEmbeddings merges embedding hits by their best cosine (no lexical searcher).
func (s *Searcher) rankEmbeddings(queries []string, k int) []Hit {
	best := map[string]Hit{}
	for _, q := range queries {
		for _, h := range s.Problems.Problems(q, k+10) {
			if cur, ok := best[h.ID]; !ok || h.Score > cur.Score {
				best[h.ID] = Hit{ID: h.ID, Score: h.Score, Query: q}
			}
		}
	}
	all := make([]Hit, 0, len(best))
	for _, h := range best {
		h.Strength = Label(h.Score)
		all = append(all, h)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		return all[i].ID < all[j].ID
	})
	return all
}

// Label returns the strength label of a cosine.
func Label(score float32) string {
	switch {
	case score >= StrongThreshold:
		return Strong
	case score >= MatchThreshold:
		return Match
	default:
		return Weak
	}
}
