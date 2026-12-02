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

// Searcher runs idea searches. Expander may be nil (embedding fallback only).
type Searcher struct {
	Problems ProblemSearcher
	Expander Expander
	Indexed  int
}

// MaxQueries caps the expander's sub-queries.
const MaxQueries = 6

// Search returns up to k matches and, when fewer than minMatches matched, up to weakK weak hits.
func (s *Searcher) Search(ctx context.Context, text string, k int) Result {
	text = strings.TrimSpace(text)
	res := Result{Idea: text, Expander: "embeddings", Indexed: s.Indexed, Matches: []Hit{}, Weak: []Hit{}}
	if text == "" || s.Problems == nil || k <= 0 {
		return res
	}
	queries := []string{text}
	if s.Expander != nil {
		subs, err := s.Expander.Expand(ctx, text)
		if err != nil {
			res.ExpandErr = err.Error()
		} else {
			res.Expander = s.Expander.Name()
			seen := map[string]bool{strings.ToLower(text): true}
			for _, q := range subs {
				q = strings.TrimSpace(q)
				if q == "" || seen[strings.ToLower(q)] {
					continue
				}
				seen[strings.ToLower(q)] = true
				queries = append(queries, q)
				if len(queries) > MaxQueries {
					break
				}
			}
		}
	}
	res.Queries = queries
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
	if len(all) > 0 {
		res.Best = all[0].Score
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
