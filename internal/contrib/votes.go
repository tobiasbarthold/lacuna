package contrib

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Reactions is GitHub's reaction summary of an issue.
type Reactions struct {
	PlusOne  int `json:"+1"`
	MinusOne int `json:"-1"`
	Laugh    int `json:"laugh"`
	Hooray   int `json:"hooray"`
	Confused int `json:"confused"`
	Heart    int `json:"heart"`
	Rocket   int `json:"rocket"`
	Eyes     int `json:"eyes"`
	Total    int `json:"total_count"`
}

// Up counts approving reactions (👍 ❤️ 🎉 🚀).
func (r Reactions) Up() int { return r.PlusOne + r.Heart + r.Hooray + r.Rocket }

// Down counts disapproving reactions (👎).
func (r Reactions) Down() int { return r.MinusOne }

// OwnerContribution is the scores owner kind for per-issue votes on links and corrections.
const OwnerContribution = "contribution"

// Vote scorers written by ApplyVotes.
const (
	ScorerVotes     = "votes"      // up − down
	ScorerVotesUp   = "votes_up"   // 👍 ❤️ 🎉 🚀
	ScorerVotesDown = "votes_down" // 👎
)

// VoteStats reports ApplyVotes.
type VoteStats struct {
	Issues  int            `json:"issues_with_reactions"`
	Targets map[string]int `json:"targets"` // per owner kind
}

// ApplyVotes turns issue reactions into scores: vote issues and contributed problems count
// for their problem (or item), link and correction issues for the contribution itself
// (owner kind "contribution", id "issue:<n>"). Votes are separate scores; the global
// ranking does not use them.
func ApplyVotes(ctx context.Context, st *store.Store, cs []Contribution, issues []Issue, now time.Time) (VoteStats, error) {
	stats := VoteStats{Targets: map[string]int{}}
	reactions := map[int]Reactions{}
	for _, is := range issues {
		reactions[is.Number] = is.Reactions
	}
	type key struct{ kind, id string }
	up, down := map[key]int{}, map[key]int{}
	for _, c := range cs {
		r, ok := reactions[c.Issue]
		if c.Test || !ok || r.Up()+r.Down() == 0 {
			continue
		}
		stats.Issues++
		var k key
		switch c.Kind {
		case KindVote:
			k = key{c.Vote.Kind, c.Vote.ID}
		case KindProblem:
			k = key{model.OwnerProblem, communityID(c.Issue)}
		default:
			k = key{OwnerContribution, fmt.Sprintf("issue:%d", c.Issue)}
		}
		if k.kind == model.OwnerProblem {
			id, ok, err := store.ResolveProblem(ctx, st.DB, k.id)
			if err != nil {
				return stats, err
			}
			if !ok {
				continue
			}
			k.id = id
		}
		up[k] += r.Up()
		down[k] += r.Down()
	}
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()
	for _, kind := range []string{model.OwnerProblem, model.OwnerItem, OwnerContribution} {
		vals := map[string]map[string]float64{ScorerVotes: {}, ScorerVotesUp: {}, ScorerVotesDown: {}}
		for k := range up {
			if k.kind != kind {
				continue
			}
			vals[ScorerVotes][k.id] = float64(up[k] - down[k])
			vals[ScorerVotesUp][k.id] = float64(up[k])
			vals[ScorerVotesDown][k.id] = float64(down[k])
			stats.Targets[kind]++
		}
		for _, scorer := range []string{ScorerVotes, ScorerVotesUp, ScorerVotesDown} {
			if err := store.ReplaceScores(ctx, tx, kind, scorer, vals[scorer], now); err != nil {
				return stats, err
			}
		}
	}
	return stats, tx.Commit()
}

// FetchIssues lists all issues (open and closed) carrying label, with reaction counts,
// through the GitHub REST API (one request per 100 issues).
func FetchIssues(ctx context.Context, client *httpx.Client, apiBase, repo, label, token string) ([]Issue, error) {
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	opts := []httpx.Option{httpx.NoCache(), httpx.WithHeader("Accept", "application/vnd.github+json")}
	if token != "" {
		opts = append(opts, httpx.WithHeader("Authorization", "Bearer "+token))
	}
	var out []Issue
	for page := 1; page <= 100; page++ {
		q := url.Values{"state": {"all"}, "per_page": {"100"}, "page": {fmt.Sprint(page)}, "sort": {"created"}, "direction": {"asc"}}
		if label != "" {
			q.Set("labels", label)
		}
		resp, err := client.Get(ctx, apiBase+"/repos/"+repo+"/issues?"+q.Encode(), opts...)
		if err != nil {
			return nil, err
		}
		var batch []Issue
		if err := json.Unmarshal(resp.Body, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}
