package rank

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Problem score (Go port of pipeline/problems.py, docs/ranking.md §8):
//
//	score = 0.35 fame + 0.25 momentum + 0.20 centrality + 0.20 tractability   (solved: 0)
var (
	problemWeights = map[string]float64{"fame": 0.35, "momentum": 0.25, "centrality": 0.20, "tractability": 0.20}
	difficultyTags = map[string]float64{"easy": 1.0, "medium": 0.6, "hard": 0.3, "very hard": 0.1, "famous": 0.1, "": 0.5}
)

const momentumRef = 20

// ProblemInput is one problem's raw inputs (field names as in problems.py rows).
type ProblemInput struct {
	ID             string  `json:"id"`
	PageViews30d   float64 `json:"pageviews_30d"`
	Citations      float64 `json:"citations"`
	PrizeUSD       float64 `json:"prize_usd"`
	NewPapers90d   float64 `json:"new_papers_90d"`
	PageRank       float64 `json:"pagerank"`
	PartialResults int     `json:"partial_results"`
	HasLean        bool    `json:"has_lean"`
	Difficulty     string  `json:"difficulty"`
	Status         string  `json:"status"`
}

// ProblemScore is the score and its components, each in [0, 1].
type ProblemScore struct {
	Score        float64 `json:"score"`
	Fame         float64 `json:"fame"`
	Momentum     float64 `json:"momentum"`
	Centrality   float64 `json:"centrality"`
	Tractability float64 `json:"tractability"`
}

func sat(x, ref float64) float64 {
	return math.Min(1, math.Log1p(math.Max(x, 0))/math.Log1p(ref))
}

// DifficultyScore maps a difficulty tag or a numeric 0..100 difficulty (higher = harder) to [0, 1].
func DifficultyScore(d string) float64 {
	s := strings.ToLower(strings.TrimSpace(d))
	if v, ok := difficultyTags[s]; ok {
		return v
	}
	x, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(x) || math.IsInf(x, 0) {
		return 0.5
	}
	return math.Min(1, math.Max(0, 1-x/100))
}

// percentileRanks returns tie-averaged ranks scaled to [0, 1] (single value: 0.5).
func percentileRanks(v []float64) []float64 {
	n := len(v)
	out := make([]float64, n)
	if n == 1 {
		out[0] = 0.5
		return out
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return v[order[a]] < v[order[b]] })
	for i := 0; i < n; {
		j := i
		for j+1 < n && v[order[j+1]] == v[order[i]] {
			j++
		}
		r := (float64(i+j) / 2) / float64(n-1)
		for k := i; k <= j; k++ {
			out[order[k]] = r
		}
		i = j + 1
	}
	return out
}

func round6(x float64) float64 { return math.Round(x*1e6) / 1e6 }

// ScoreProblems scores all problems (centrality is relative to the given set).
func ScoreProblems(rows []ProblemInput) map[string]ProblemScore {
	pr := make([]float64, len(rows))
	for i, r := range rows {
		pr[i] = r.PageRank
	}
	cent := percentileRanks(pr)
	out := make(map[string]ProblemScore, len(rows))
	for i, p := range rows {
		fame := 0.5*sat(p.PageViews30d, 100_000) + 0.3*sat(p.Citations, 1_000) + 0.2*sat(p.PrizeUSD, 1_000_000)
		mom := sat(p.NewPapers90d, momentumRef)
		partial := p.PartialResults
		if p.Status == "partial" {
			partial++
		}
		partial = min(partial, 3)
		lean := 0.0
		if p.HasLean {
			lean = 1
		}
		tract := 0.4*lean + 0.3*float64(partial)/3 + 0.3*DifficultyScore(p.Difficulty)
		s := problemWeights["fame"]*fame + problemWeights["momentum"]*mom + problemWeights["centrality"]*cent[i] +
			problemWeights["tractability"]*tract
		if p.Status == "solved" {
			s = 0
		}
		out[p.ID] = ProblemScore{Score: round6(s), Fame: round6(fame), Momentum: round6(mom),
			Centrality: round6(cent[i]), Tractability: round6(tract)}
	}
	return out
}

// Problem signal names written by the pageviews step.
const (
	SignalPageviews30d = "wiki_pageviews_30d"
	signalPageviews90d = "wiki_pageviews_90d"
)

// WikiTitles returns the English Wikipedia article titles a problem is backed by: meta
// wiki_article (Wikipedia list entries) and the en.wikipedia.org URLs in meta wikipedia and
// meta references (formal-conjectures / Erdős references).
func WikiTitles(meta map[string]any) []string {
	var out []string
	add := func(t string) {
		t = strings.ReplaceAll(strings.TrimSpace(t), " ", "_")
		if t == "" {
			return
		}
		// Reference parsers sometimes cut a closing parenthesis ("Sunflower_(mathematics").
		if strings.Count(t, "(") == strings.Count(t, ")")+1 {
			t += ")"
		}
		for _, o := range out {
			if o == t {
				return
			}
		}
		out = append(out, t)
	}
	if a, _ := meta["wiki_article"].(string); a != "" {
		add(a)
	}
	var refs []string
	// meta.wikipedia (Wikipedia links of formal-conjectures / Erdős entries) and Wikipedia
	// articles among their references (review I6: more problems with pageviews).
	for _, key := range []string{"wikipedia", "references"} {
		switch w := meta[key].(type) {
		case string:
			refs = append(refs, w)
		case []any:
			for _, x := range w {
				if s, ok := x.(string); ok {
					refs = append(refs, s)
				}
			}
		}
	}
	for _, r := range refs {
		u, err := url.Parse(strings.TrimSpace(r))
		if err != nil || !strings.EqualFold(strings.TrimPrefix(u.Hostname(), "www."), "en.wikipedia.org") ||
			!strings.HasPrefix(u.Path, "/wiki/") {
			continue
		}
		add(strings.TrimPrefix(u.Path, "/wiki/")) // u.Path is already unescaped
	}
	sort.Strings(out)
	return out
}

// Pageviews fetches 30-day English Wikipedia pageviews (Wikimedia REST API, keyless) through
// the polite HTTP client (User-Agent, rate limit, cache).
type Pageviews struct {
	HTTP *httpx.Client
	Base string // default https://wikimedia.org/api/rest_v1/metrics/pageviews/per-article/en.wikipedia/all-access/user/
	Now  func() time.Time
	// Limit caps the number of articles (0 = all); MaxFailures stops after that many errors.
	Limit       int
	MaxFailures int
}

// DefaultPageviewsBase is the per-article endpoint (user agents only, all access methods).
const DefaultPageviewsBase = "https://wikimedia.org/api/rest_v1/metrics/pageviews/per-article/en.wikipedia/all-access/user/"

// Fetch returns the summed daily views of the 30 days ending yesterday (UTC) per title.
// Titles without data (404) get 0; failed titles are missing from the result.
func (p *Pageviews) Fetch(ctx context.Context, titles []string) (map[string]float64, error) {
	base := p.Base
	if base == "" {
		base = DefaultPageviewsBase
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	maxFail := p.MaxFailures
	if maxFail <= 0 {
		maxFail = 20
	}
	end := now().UTC().AddDate(0, 0, -1)
	start := end.AddDate(0, 0, -29)
	out := map[string]float64{}
	var errs []error
	fails := 0
	for i, t := range titles {
		if p.Limit > 0 && i >= p.Limit {
			break
		}
		u := base + url.PathEscape(t) + "/daily/" + start.Format("20060102") + "/" + end.Format("20060102")
		resp, err := p.HTTP.Get(ctx, u, httpx.WithTTL(20*time.Hour), httpx.WithHeader("Accept", "application/json"))
		var se *httpx.StatusError
		switch {
		case errors.As(err, &se) && se.Code == 404:
			out[t] = 0
			continue
		case err != nil:
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			fails++
			if fails <= 3 {
				errs = append(errs, err)
			}
			if fails >= maxFail {
				errs = append(errs, fmt.Errorf("pageviews: giving up after %d failures", fails))
				return out, errors.Join(errs...)
			}
			continue
		}
		var pv struct {
			Items []struct {
				Views float64 `json:"views"`
			} `json:"items"`
		}
		if err := json.Unmarshal(resp.Body, &pv); err != nil {
			errs = append(errs, fmt.Errorf("pageviews %s: %w", t, err))
			continue
		}
		sum := 0.0
		for _, it := range pv.Items {
			sum += it.Views
		}
		out[t] = sum
	}
	return out, errors.Join(errs...)
}

// problemRow is what problem ranking needs from the store.
type problemRow struct {
	ID         string
	Status     string
	PrizeUSD   float64
	Difficulty string
	LeanName   string
	Meta       map[string]any
}

func loadProblems(ctx context.Context, st *store.Store) ([]problemRow, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT id, status, prize_usd, difficulty, lean_name, meta FROM problems ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []problemRow
	for rows.Next() {
		var p problemRow
		var meta string
		if err := rows.Scan(&p.ID, &p.Status, &p.PrizeUSD, &p.Difficulty, &p.LeanName, &meta); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(meta), &p.Meta)
		out = append(out, p)
	}
	return out, rows.Err()
}

// latestProblemSignals returns the latest value of a signal per problem id.
func latestProblemSignals(ctx context.Context, st *store.Store, name string) (map[string]float64, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT s.item_id, s.value FROM signals s JOIN problems p ON p.id = s.item_id
		WHERE s.name = ? ORDER BY s.item_id, s.observed_at`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var id string
		var v float64
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v // ordered by time: the last one wins
	}
	return out, rows.Err()
}

func scoresOf(ctx context.Context, st *store.Store, kind, scorer string) (map[string]float64, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT owner_id, value FROM scores WHERE owner_kind = ? AND scorer = ?`, kind, scorer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var id string
		var v float64
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		out[id] = v
	}
	return out, rows.Err()
}

// momentum90 counts, per problem, distinct papers published in (ref-90d, ref] that address it or
// are linked by an exact/community/LLM edge (same rule as link's momentum_7d/30d).
func momentum90(ctx context.Context, st *store.Store, ref int64) (map[string]float64, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT e.dst, COUNT(DISTINCT e.src) FROM edges e
		JOIN items i ON i.id = e.src JOIN problems p ON p.id = e.dst
		WHERE i.kind = 'paper' AND i.published_at > ? AND i.published_at <= ?
		  AND (e.type = 'addresses' OR e.origin != 'embed')
		GROUP BY e.dst`, ref-90*day, ref)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var id string
		var n float64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// paperCitations returns, for paper-question problems (paper:<arxiv id>#q<n>), the latest
// citation count of the stating paper (INSPIRE "citations" signal), keyed by problem id.
func paperCitations(ctx context.Context, st *store.Store, ps []problemRow) (map[string]float64, error) {
	out := map[string]float64{}
	stmt, err := st.DB.PrepareContext(ctx, `SELECT value FROM signals WHERE item_id = ? AND name = 'citations' ORDER BY observed_at DESC LIMIT 1`)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	for _, p := range ps {
		if !strings.HasPrefix(p.ID, "paper:") {
			continue
		}
		aid := strings.TrimPrefix(p.ID, "paper:")
		if i := strings.IndexByte(aid, '#'); i >= 0 {
			aid = aid[:i]
		}
		id, ok, err := store.ResolveKey(ctx, st.DB, "arxiv:"+aid)
		if err != nil || !ok {
			continue
		}
		var v float64
		if err := stmt.QueryRowContext(ctx, id).Scan(&v); err == nil {
			out[p.ID] = v
		}
	}
	return out, nil
}
