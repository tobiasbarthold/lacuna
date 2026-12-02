package rank

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Scorer names in the scores table (docs/ranking.md "Go inference").
const (
	// Items (owner_kind "item").
	ScorerRaw    = "raw"    // kind-specific raw impact: LightGBM score (papers) or signals formula
	ScorerImpact = "impact" // comparable impact in (0, 1): percentile within (kind, field), trailing 30 days
	ScorerTop    = "top"    // Top view: -ln(1 - impact) * 2^(-age / 3 days)
	// Problems (owner_kind "problem"); pagerank / momentum_7d / momentum_30d come from lacuna link.
	ScorerProblem      = "problem_score"
	ScorerFame         = "fame"
	ScorerMomentum     = "momentum"
	ScorerCentrality   = "centrality"
	ScorerTractability = "tractability"
	ScorerMomentum90   = "momentum_90d"  // papers linked in the last 90 days (count)
	ScorerPageviews    = "pageviews_30d" // Wikipedia pageviews of the last 30 days (count, wiki-backed problems)
)

// View parameters.
const (
	ImpactWindowDays = 30  // trailing window of the impact percentile
	ImpactShrink     = 5.0 // percentiles of n items are shrunk to 0.5 by n/(n+ImpactShrink)
	TopHalfLifeDays  = 3.0
	// TopMaxAgeDays: items older than this get no stored Top score (the server reads a missing
	// one as 0). At 7 half-lives even a top-0.1 % item scores below a fresh median item, and
	// not rewriting the decayed scores of every old item keeps daily snapshot deltas small.
	TopMaxAgeDays = 21
)

// Options configures Run.
type Options struct {
	Registry Registry // nil = DefaultRegistry
	Full     bool     // recompute every paper model score
	// Pageviews fetches Wikipedia pageviews before scoring problems (nil = offline: use stored values).
	Pageviews *Pageviews
	// Citations fetches OpenAlex citation counts of the problems' stating literature (nil =
	// offline: use stored values).
	Citations *Citations
	VecModel  string // vectors.model of doc embeddings (default embed.DefaultModel)
	Workers   int
	Now       time.Time // computed_at of written scores (default time.Now)
	// Corpus is the arXiv reference corpus (lacuna corpus update) for the paper model's novelty
	// and topic features; nil = only the DB's papers (windows before the first DB paper then
	// use training medians).
	Corpus *corpus.DB
	Logf   func(format string, args ...any)
}

// KindStats summarises one kind.
type KindStats struct {
	Items    int    `json:"items"`
	Rescored int    `json:"rescored"`
	Scorer   string `json:"scorer"`
}

// Stats summarises a run.
type Stats struct {
	RefTime         time.Time                `json:"ref_time"`
	Kinds           map[model.Kind]KindStats `json:"kinds"`
	Problems        int                      `json:"problems"`
	WikiProblems    int                      `json:"wiki_problems"`
	PageviewsTitles int                      `json:"pageviews_titles"`
	PageviewsErr    string                   `json:"pageviews_error,omitempty"`
	CitedProblems   int                      `json:"cited_problems"` // problems with a citation count > 0 (INSPIRE / OpenAlex)
	Timings         map[string]string        `json:"timings"`
}

// RefTime is the reference time of a DB: the latest crawl sighting of any item (falls back to
// the latest first_seen_at / published_at). Everything time-dependent in Run uses it.
func RefTime(ctx context.Context, st *store.Store) (int64, error) {
	var ref sql.NullInt64
	err := st.DB.QueryRowContext(ctx, `SELECT MAX(v) FROM (SELECT MAX(seen_at) AS v FROM item_sources
		UNION ALL SELECT MAX(first_seen_at) FROM items UNION ALL SELECT MAX(published_at) FROM items)`).Scan(&ref)
	if err != nil {
		return 0, err
	}
	return ref.Int64, nil
}

// Run computes and stores all global rankings. Same DB (incl. its previous scores) and same
// binary → same scores; nothing depends on the wall clock except computed_at and the pageview
// fetch, whose results are stored as signals before scoring.
func Run(ctx context.Context, st *store.Store, opt Options) (Stats, error) {
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	if opt.VecModel == "" {
		opt.VecModel = embed.DefaultModel
	}
	if opt.Registry == nil {
		r, err := DefaultRegistry()
		if err != nil {
			return Stats{}, err
		}
		opt.Registry = r
	}
	stats := Stats{Kinds: map[model.Kind]KindStats{}, Timings: map[string]string{}}
	t0 := time.Now()
	lap := func(name string) {
		stats.Timings[name] = time.Since(t0).Round(time.Millisecond).String()
		t0 = time.Now()
	}
	ref, err := RefTime(ctx, st)
	if err != nil {
		return stats, err
	}
	stats.RefTime = time.Unix(ref, 0).UTC()
	items, _, err := loadItems(ctx, st)
	if err != nil {
		return stats, err
	}
	lap("load")
	prevRaw, err := scoresOf(ctx, st, model.OwnerItem, ScorerRaw)
	if err != nil {
		return stats, err
	}
	byKind := map[model.Kind][]*itemRow{}
	for _, it := range items {
		byKind[it.Kind] = append(byKind[it.Kind], it)
	}
	kinds := make([]model.Kind, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i] < kinds[j] })
	raw := map[string]float64{}
	names := map[model.Kind]string{}
	metas := map[string]string{}
	for _, k := range kinds {
		sc, ok := opt.Registry[k]
		if !ok {
			sc = signalsScorer{spec: SignalsSpec{Kind: k, CrossWeight: 1}}
		}
		prevName, err := st.GetMeta(ctx, "rank.scorer."+string(k))
		if err != nil {
			return stats, err
		}
		env := &Env{Store: st, Ref: ref, Full: opt.Full, PrevRaw: prevRaw, PrevScorer: prevName,
			VecModel: opt.VecModel, Workers: opt.Workers, Logf: opt.Logf, Rescored: -1, Corpus: opt.Corpus, Meta: map[string]string{}}
		vals, err := sc.Score(ctx, env, byKind[k])
		if err != nil {
			return stats, fmt.Errorf("score %s: %w", k, err)
		}
		if env.Rescored < 0 {
			env.Rescored = len(byKind[k])
		}
		for id, v := range vals {
			raw[id] = v
		}
		names[k] = sc.Name()
		for mk, mv := range env.Meta {
			metas[mk] = mv
		}
		stats.Kinds[k] = KindStats{Items: len(byKind[k]), Rescored: env.Rescored, Scorer: sc.Name()}
		lap("score_" + string(k))
	}
	impact := Impact(items, raw)
	top := map[string]float64{}
	for _, it := range items {
		if p, ok := impact[it.ID]; ok && ref-it.Date() <= TopMaxAgeDays*day {
			top[it.ID] = TopScore(p, ref-it.Date())
		}
	}
	lap("impact_top")
	err = inTx(ctx, st, func(tx *sql.Tx) error {
		for _, w := range []struct {
			name string
			v    map[string]float64
		}{{ScorerRaw, raw}, {ScorerImpact, impact}, {ScorerTop, top}} {
			if err := store.ReplaceScores(ctx, tx, model.OwnerItem, w.name, w.v, opt.Now); err != nil {
				return err
			}
		}
		for k, n := range names {
			if err := setMeta(ctx, tx, "rank.scorer."+string(k), n); err != nil {
				return err
			}
		}
		for k, v := range metas {
			if err := setMeta(ctx, tx, k, v); err != nil {
				return err
			}
		}
		return setMeta(ctx, tx, "rank.ref_time", stats.RefTime.Format(time.RFC3339))
	})
	if err != nil {
		return stats, err
	}
	lap("write_items")
	if err := rankProblems(ctx, st, opt, ref, &stats, lap); err != nil {
		return stats, err
	}
	js, _ := json.Marshal(stats)
	if err := st.SetMeta(ctx, "rank.last_summary", string(js)); err != nil {
		return stats, err
	}
	return stats, nil
}

func rankProblems(ctx context.Context, st *store.Store, opt Options, ref int64, stats *Stats, lap func(string)) error {
	ps, err := loadProblems(ctx, st)
	if err != nil {
		return err
	}
	stats.Problems = len(ps)
	titles := map[string][]string{}
	var all []string
	seen := map[string]bool{}
	for _, p := range ps {
		ts := WikiTitles(p.Meta)
		if len(ts) == 0 {
			continue
		}
		titles[p.ID] = ts
		for _, t := range ts {
			if !seen[t] {
				seen[t] = true
				all = append(all, t)
			}
		}
	}
	sort.Strings(all)
	stats.WikiProblems = len(titles)
	stats.PageviewsTitles = len(all)
	if opt.Pageviews != nil && len(all) > 0 {
		views, ferr := opt.Pageviews.Fetch(ctx, all)
		if ferr != nil {
			stats.PageviewsErr = ferr.Error()
			opt.Logf("rank: pageviews: %v", ferr)
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		err := inTx(ctx, st, func(tx *sql.Tx) error {
			for id, ts := range titles {
				best, ok := 0.0, false
				for _, t := range ts {
					if v, has := views[t]; has {
						best, ok = math.Max(best, v), true
					}
				}
				if ok {
					if err := store.SaveProblemSignals(ctx, tx, id, map[string]float64{SignalPageviews30d: best}, opt.Now); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		lap("pageviews")
	}
	pv30, err := latestProblemSignals(ctx, st, SignalPageviews30d)
	if err != nil {
		return err
	}
	pv90, err := latestProblemSignals(ctx, st, signalPageviews90d)
	if err != nil {
		return err
	}
	pr, err := scoresOf(ctx, st, model.OwnerProblem, "pagerank")
	if err != nil {
		return err
	}
	mom, err := momentum90(ctx, st, ref)
	if err != nil {
		return err
	}
	cites, err := paperCitations(ctx, st, ps)
	if err != nil {
		return err
	}
	var oa map[string]float64
	if opt.Citations != nil {
		oa, err = fetchCitations(ctx, st, opt.Citations, ps, opt.Now, opt.Logf)
		lap("citations")
	} else {
		oa, err = latestProblemSignals(ctx, st, SignalCitations)
	}
	if err != nil {
		return err
	}
	for id, v := range oa {
		cites[id] = max(cites[id], v)
	}
	for _, v := range cites {
		if v > 0 {
			stats.CitedProblems++
		}
	}
	rows := make([]ProblemInput, len(ps))
	pageviews := map[string]float64{}
	for i, p := range ps {
		views, ok := pv30[p.ID]
		if !ok {
			if v90, has := pv90[p.ID]; has {
				views, ok = v90/3, true // the catalog crawl stores 90-day sums for Wikipedia list entries
			} else if v, has := p.Meta[signalPageviews90d].(float64); has {
				views, ok = v/3, true
			}
		}
		if ok {
			pageviews[p.ID] = views
		}
		rows[i] = ProblemInput{ID: p.ID, PageViews30d: views, Citations: cites[p.ID], PrizeUSD: p.PrizeUSD,
			NewPapers90d: mom[p.ID], PageRank: pr[p.ID], HasLean: p.LeanName != "", Difficulty: p.Difficulty, Status: p.Status}
	}
	sc := ScoreProblems(rows)
	out := map[string]map[string]float64{}
	for _, n := range []string{ScorerProblem, ScorerFame, ScorerMomentum, ScorerCentrality, ScorerTractability} {
		out[n] = make(map[string]float64, len(sc))
	}
	for id, s := range sc {
		out[ScorerProblem][id] = s.Score
		out[ScorerFame][id] = s.Fame
		out[ScorerMomentum][id] = s.Momentum
		out[ScorerCentrality][id] = s.Centrality
		out[ScorerTractability][id] = s.Tractability
	}
	out[ScorerMomentum90] = mom
	out[ScorerPageviews] = pageviews
	lap("score_problems")
	err = inTx(ctx, st, func(tx *sql.Tx) error {
		names := make([]string, 0, len(out))
		for n := range out {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if err := store.ReplaceScores(ctx, tx, model.OwnerProblem, n, out[n], opt.Now); err != nil {
				return err
			}
		}
		return nil
	})
	lap("write_problems")
	return err
}

// Impact turns raw scores into comparable percentiles: for each item, the mid-rank percentile
// of its raw score among items of the same kind and field whose feed date lies in the trailing
// ImpactWindowDays days (same-day items included), shrunk towards 0.5 for small groups.
func Impact(items []*itemRow, raw map[string]float64) map[string]float64 {
	type entry struct {
		id  string
		day int64
		v   float64
	}
	groups := map[string][]entry{}
	for _, it := range items {
		v, ok := raw[it.ID]
		if !ok || math.IsNaN(v) {
			continue
		}
		key := string(it.Kind) + "|" + string(it.PrimaryField())
		groups[key] = append(groups[key], entry{it.ID, floorDiv(it.Date(), day), v})
	}
	out := map[string]float64{}
	for _, g := range groups {
		sort.Slice(g, func(i, j int) bool {
			if g[i].day != g[j].day {
				return g[i].day < g[j].day
			}
			return g[i].id < g[j].id
		})
		lo := 0
		for i := 0; i < len(g); {
			j := i
			for j < len(g) && g[j].day == g[i].day {
				j++
			}
			d := g[i].day
			for lo < len(g) && g[lo].day <= d-ImpactWindowDays {
				lo++
			}
			win := make([]float64, 0, j-lo)
			for _, e := range g[lo:j] {
				win = append(win, e.v)
			}
			sort.Float64s(win)
			n := float64(len(win))
			for _, e := range g[i:j] {
				less := sort.SearchFloat64s(win, e.v)
				upTo := sort.Search(len(win), func(k int) bool { return win[k] > e.v })
				p := ((float64(less)+float64(upTo-1))/2 + 0.5) / n
				out[e.id] = round9(0.5 + (p-0.5)*n/(n+ImpactShrink))
			}
			i = j
		}
	}
	return out
}

// TopScore is the Top view: tail-emphasised impact with a 3-day half-life.
func TopScore(impact float64, ageSec int64) float64 {
	a := math.Max(0, float64(ageSec)/day)
	return round9(-math.Log(1-math.Min(impact, 1-1e-9)) * math.Exp2(-a/TopHalfLifeDays))
}

func setMeta(ctx context.Context, tx *sql.Tx, k, v string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v)
	return err
}

func inTx(ctx context.Context, st *store.Store, fn func(tx *sql.Tx) error) error {
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
