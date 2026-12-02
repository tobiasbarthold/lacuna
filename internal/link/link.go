// Package link builds Lacuna's graph: embeddings for items and problems (pure Go,
// internal/embed), paper<->problem and problem<->problem edges (embedding similarity,
// exact references, explicit source structure), PageRank centrality and per-problem
// "movement" (newly linked papers). Thresholds are measured in docs/embeddings.md.
package link

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Encoder turns text into an L2-normalised vector.
type Encoder interface {
	Encode(text string) []float32
}

// Options configure a link run. Zero values take the documented defaults.
type Options struct {
	Model        string  // vector model key in the vectors table (default embed.DefaultModel)
	Dim          int     // vector dimension (default 256)
	TopKItem     int     // max problems linked per item (default 5)
	MinMention   float32 // cosine for an item->problem "mentions" edge (default DefaultMinMention)
	MinAddress   float32 // cosine for "addresses": the item's best problem only (default DefaultMinAddress)
	TopKRelated  int     // max related problems per problem (default 5)
	MinRelated   float32 // cosine for problem<->problem "related", mutual top-k (default DefaultMinRelated)
	MinDuplicate float32 // cosine above which a one-sided top-k neighbour is kept too (default DefaultMinDuplicate)
	Full         bool    // recompute all embedding edges even if nothing changed
	KNN          *KNN    // precomputed neighbours of another vector space (SPECTER2): edges come from here
	EmbedOnly    bool    // only store missing/changed vectors (for pipeline/embed/specter_link.py), no edges
	Now          time.Time
	Logf         func(format string, args ...any)
}

// potion-science-32M thresholds, chosen on the eval set (docs/embeddings.md §4): the published
// snapshot links with SPECTER2 (Specter2Thresholds, KNN); these apply to local runs without a
// kNN file. Mentions below 0.70 are mostly noise (random pairs pass 0.65 at 1.3 %), the best
// hit at >= 0.75 is a citing problem 3-5x more often than lower bands, and 0.70 is the median
// cosine of citing paper pairs (problem<->problem "related").
const (
	DefaultMinMention   float32 = 0.70
	DefaultMinAddress   float32 = 0.75
	DefaultMinRelated   float32 = 0.70
	DefaultMinDuplicate float32 = 0.90
)

// Scorer names written to the scores table.
const (
	ScorerPageRank   = "pagerank"
	ScorerMomentum7  = "momentum_7d"
	ScorerMomentum30 = "momentum_30d"
)

// Stats summarises a run.
type Stats struct {
	EmbeddedItems    int                      `json:"embedded_items"`
	EmbeddedProblems int                      `json:"embedded_problems"`
	LinkedItems      int                      `json:"linked_items"`
	RelatedProblems  int                      `json:"related_recomputed"`
	Edges            map[string]int           `json:"edges"`
	PageRankNodes    int                      `json:"pagerank_nodes"`
	Momentum7        int                      `json:"problems_with_momentum_7d"`
	Momentum30       int                      `json:"problems_with_momentum_30d"`
	EdgeModel        string                   `json:"edge_model"` // vector space of the embedding edges
	Timings          map[string]time.Duration `json:"timings"`
}

func (o *Options) defaults() {
	if o.Model == "" {
		o.Model = embed.DefaultModel
	}
	if o.Dim == 0 {
		o.Dim = 256
	}
	if o.TopKItem == 0 {
		o.TopKItem = 5
	}
	if o.MinMention == 0 {
		o.MinMention = DefaultMinMention
	}
	if o.MinAddress == 0 {
		o.MinAddress = DefaultMinAddress
	}
	if o.TopKRelated == 0 {
		o.TopKRelated = 5
	}
	if o.MinDuplicate == 0 {
		o.MinDuplicate = DefaultMinDuplicate
	}
	if o.MinRelated == 0 {
		o.MinRelated = DefaultMinRelated
	}
	if o.Now.IsZero() {
		o.Now = time.Now().UTC()
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
}

const (
	metaLastRun = "link.last_run."
	// MetaEdgeModel records the vector space of the stored embedding edges (snapshot meta).
	MetaEdgeModel = "link.edge_model"
)

// Run embeds what is missing or changed, refreshes edges, PageRank and momentum.
func Run(ctx context.Context, st *store.Store, enc Encoder, opt Options) (Stats, error) {
	opt.defaults()
	stats := Stats{Timings: map[string]time.Duration{}}
	t0 := time.Now()
	lap := func(name string) {
		stats.Timings[name] = time.Since(t0).Round(time.Millisecond)
		opt.Logf("link: %s done in %v", name, stats.Timings[name])
		t0 = time.Now()
	}
	var lastRun int64
	if v, err := st.GetMeta(ctx, metaLastRun+opt.Model); err != nil {
		return stats, err
	} else if v != "" {
		lastRun, _ = strconv.ParseInt(v, 10, 64)
	}
	runStart := opt.Now

	// 1. embeddings
	changedItems, err := embedKind(ctx, st, enc, opt, model.OwnerItem, lastRun)
	if err != nil {
		return stats, err
	}
	changedProblems, err := embedKind(ctx, st, enc, opt, model.OwnerProblem, lastRun)
	if err != nil {
		return stats, err
	}
	orphans, err := st.DeleteOrphanVectors(ctx)
	if err != nil {
		return stats, err
	}
	stats.EmbeddedItems, stats.EmbeddedProblems = len(changedItems), len(changedProblems)
	problemsChanged := len(changedProblems) > 0 || orphans > 0 || opt.Full || lastRun == 0
	lap("embed")
	if opt.EmbedOnly { // the last-run mark stays: the following full run still sees these rows as changed
		return stats, nil
	}

	edgeModel, err := st.GetMeta(ctx, MetaEdgeModel)
	if err != nil {
		return stats, err
	}
	if opt.KNN != nil && edgeModel != opt.KNN.Model && len(opt.KNN.MissingProblems) > 0 {
		// Switching spaces replaces every embedding edge; with problems still missing from the
		// kNN file (SPECTER2 cache not complete yet) that would leave most problems unlinked.
		opt.Logf("link: kNN %s lacks %d problems: keeping the %s graph until the cache is complete", opt.KNN.Model, len(opt.KNN.MissingProblems), edgeModel)
		opt.KNN = nil
	}
	if opt.KNN != nil {
		if err := knnEdges(ctx, st, opt, &stats, edgeModel != opt.KNN.Model, lap); err != nil {
			return stats, err
		}
		return finish(ctx, st, opt, &stats, runStart, opt.KNN.Model, lap)
	}
	if edgeModel != "" && edgeModel != opt.Model && !opt.Full {
		// The stored edges come from another space (the snapshot's SPECTER2 kNN): keep them and
		// link only new or changed items with this model; --full switches the graph back.
		opt.Logf("link: embedding edges are %s; linking only new items with %s (use --full to relink all)", edgeModel, opt.Model)
		problemsChanged = false
	} else {
		edgeModel = opt.Model
	}

	// 2. vector indexes
	probIx := embed.NewIndex(opt.Dim)
	if err := st.EachVector(ctx, model.OwnerProblem, opt.Model, probIx.AddBlob); err != nil {
		return stats, err
	}
	itemIx := embed.NewIndex(opt.Dim)
	changedSet := map[string]bool{}
	for _, id := range changedItems {
		changedSet[id] = true
	}
	if err := st.EachVector(ctx, model.OwnerItem, opt.Model, func(id string, b []byte) error {
		if problemsChanged || changedSet[id] {
			return itemIx.AddBlob(id, b)
		}
		return nil
	}); err != nil {
		return stats, err
	}
	lap("load")

	// 3. item -> problem (embedding)
	if err := linkItems(ctx, st, opt, itemIx, probIx, problemsChanged); err != nil {
		return stats, err
	}
	stats.LinkedItems = itemIx.Len()
	lap("item_problem")

	// 4. problem <-> problem (embedding)
	if problemsChanged {
		if err := relateProblems(ctx, st, opt, probIx); err != nil {
			return stats, err
		}
		stats.RelatedProblems = probIx.Len()
	}
	lap("problem_problem")
	return finish(ctx, st, opt, &stats, runStart, edgeModel, lap)
}

// knnEdges builds the embedding edges from a kNN file with its space's thresholds.
func knnEdges(ctx context.Context, st *store.Store, opt Options, stats *Stats, switched bool, lap func(string)) error {
	k := opt.KNN
	th := ThresholdsFor(k.Model)
	if k.Floor > th.Mention || k.RelatedFloor > th.Related {
		return fmt.Errorf("kNN floors %.3f / %.3f are above the %s thresholds", k.Floor, k.RelatedFloor, k.Model)
	}
	if switched {
		opt.Logf("link: switching embedding edges to %s (all items and problems relinked)", k.Model)
	}
	n, err := knnItemEdges(ctx, st, opt, th, k, switched)
	if err != nil {
		return err
	}
	stats.LinkedItems = n
	lap("item_problem")
	if err := knnRelated(ctx, st, opt, th, k, switched); err != nil {
		return err
	}
	stats.RelatedProblems = k.Problems
	lap("problem_problem")
	return nil
}

// finish adds exact/source edges, PageRank and momentum and records the run.
func finish(ctx context.Context, st *store.Store, opt Options, stats *Stats, runStart time.Time, edgeModel string, lap func(string)) (Stats, error) {
	var err error
	// 5. exact references + source structure (cheap; always recomputed)
	if err := exactEdges(ctx, st, opt); err != nil {
		return *stats, err
	}
	if _, err := st.DeleteDanglingEdges(ctx); err != nil {
		return *stats, err
	}
	lap("exact")

	// 6. PageRank + momentum
	if stats.PageRankNodes, err = pageRank(ctx, st, opt); err != nil {
		return *stats, err
	}
	if stats.Momentum7, stats.Momentum30, err = momentum(ctx, st, opt); err != nil {
		return *stats, err
	}
	lap("scores")

	if stats.Edges, err = st.CountEdges(ctx); err != nil {
		return *stats, err
	}
	stats.EdgeModel = edgeModel
	if err := st.SetMeta(ctx, MetaEdgeModel, edgeModel); err != nil {
		return *stats, err
	}
	if err := st.SetMeta(ctx, metaLastRun+opt.Model, strconv.FormatInt(runStart.Unix(), 10)); err != nil {
		return *stats, err
	}
	return *stats, nil
}

// embedKind embeds rows without a vector (or updated since lastRun) and returns their ids.
func embedKind(ctx context.Context, st *store.Store, enc Encoder, opt Options, kind string, lastRun int64) ([]string, error) {
	rows, err := st.EmbedTexts(ctx, kind, opt.Model, lastRun)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	blobs := make([][]byte, len(rows))
	parallel(len(rows), func(i int) {
		blobs[i] = embed.EncodeInt8(enc.Encode(rows[i].Text))
	})
	ids := make([]string, len(rows))
	err = inTx(ctx, st, func(tx *sql.Tx) error {
		for i, r := range rows {
			if err := store.SaveVector(ctx, tx, kind, r.ID, opt.Model, opt.Dim, blobs[i]); err != nil {
				return err
			}
			ids[i] = r.ID
		}
		return nil
	})
	opt.Logf("link: embedded %d %ss", len(ids), kind)
	return ids, err
}

func linkItems(ctx context.Context, st *store.Store, opt Options, itemIx, probIx *embed.Index, all bool) error {
	if itemIx.Len() == 0 || probIx.Len() == 0 {
		if all {
			_, err := store.DeleteEdges(ctx, st.DB, model.OriginEmbed, []model.EdgeType{model.EdgeMentions, model.EdgeAddresses}, "items")
			return err
		}
		return nil
	}
	qs := make([][]float32, itemIx.Len())
	for i := range qs {
		qs[i] = itemIx.Vector(i)
	}
	hits := probIx.SearchParallel(qs, opt.TopKItem, opt.MinMention, nil)
	return inTx(ctx, st, func(tx *sql.Tx) error {
		if all {
			if _, err := store.DeleteEdges(ctx, tx, model.OriginEmbed, []model.EdgeType{model.EdgeMentions, model.EdgeAddresses}, "items"); err != nil {
				return err
			}
		}
		for i, hs := range hits {
			src := itemIx.IDs[i]
			if !all {
				if err := store.DeleteEdgesFrom(ctx, tx, src, model.OriginEmbed); err != nil {
					return err
				}
			}
			for j, h := range hs {
				t := model.EdgeMentions
				if j == 0 && h.Score >= opt.MinAddress {
					t = model.EdgeAddresses
				}
				if err := store.SaveEdge(ctx, tx, model.Edge{Src: src, Dst: h.ID, Type: t, Weight: round4(h.Score), Origin: model.OriginEmbed}, opt.Now); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func relateProblems(ctx context.Context, st *store.Store, opt Options, probIx *embed.Index) error {
	qs := make([][]float32, probIx.Len())
	for i := range qs {
		qs[i] = probIx.Vector(i)
	}
	hits := probIx.SearchParallel(qs, opt.TopKRelated+1, opt.MinRelated, nil)
	// Mutual top-k (b in a's list and a in b's) or near-duplicate (cos >= MinDuplicate):
	// one-sided kNN edges let a few "hub" problems collect thousands of neighbours, which
	// would dominate PageRank (docs/embeddings.md §5).
	top := make([]map[int]float32, len(hits))
	for qi, hs := range hits {
		top[qi] = make(map[int]float32, opt.TopKRelated)
		for _, h := range hs {
			if h.Index == qi || len(top[qi]) == opt.TopKRelated {
				continue
			}
			top[qi][h.Index] = h.Score
		}
	}
	type pair struct{ a, b string }
	best := map[pair]float32{}
	for qi, m := range top {
		for j, sc := range m {
			_, mutual := top[j][qi]
			if !mutual && sc < opt.MinDuplicate {
				continue
			}
			a, b := probIx.IDs[qi], probIx.IDs[j]
			if b < a {
				a, b = b, a
			}
			if sc > best[pair{a, b}] {
				best[pair{a, b}] = sc
			}
		}
	}
	keys := make([]pair, 0, len(best))
	for k := range best {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].a != keys[j].a {
			return keys[i].a < keys[j].a
		}
		return keys[i].b < keys[j].b
	})
	return inTx(ctx, st, func(tx *sql.Tx) error {
		if _, err := store.DeleteEdges(ctx, tx, model.OriginEmbed, []model.EdgeType{model.EdgeRelated}, "problems"); err != nil {
			return err
		}
		for _, k := range keys {
			if err := store.SaveEdge(ctx, tx, model.Edge{Src: k.a, Dst: k.b, Type: model.EdgeRelated, Weight: round4(best[k]), Origin: model.OriginEmbed}, opt.Now); err != nil {
				return err
			}
		}
		return nil
	})
}

// exactEdges rebuilds origin=citation item<->problem edges and origin=source problem edges.
func exactEdges(ctx context.Context, st *store.Store, opt Options) error {
	type prob struct {
		id, title, statement, lean string
		meta                       map[string]any
	}
	rows, err := st.DB.QueryContext(ctx, `SELECT id, title, statement, lean_name, meta FROM problems ORDER BY id`)
	if err != nil {
		return err
	}
	var probs []prob
	for rows.Next() {
		var p prob
		var meta string
		if err := rows.Scan(&p.id, &p.title, &p.statement, &p.lean, &meta); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal([]byte(meta), &p.meta)
		probs = append(probs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	return inTx(ctx, st, func(tx *sql.Tx) error {
		if _, err := store.DeleteEdges(ctx, tx, model.OriginCitation, []model.EdgeType{model.EdgeMentions, model.EdgeAddresses}, ""); err != nil {
			return err
		}
		if _, err := store.DeleteEdges(ctx, tx, model.OriginSource, []model.EdgeType{model.EdgeRelated, model.EdgeDependsOn, model.EdgeImplies}, ""); err != nil {
			return err
		}
		save := func(e model.Edge) error { return store.SaveEdge(ctx, tx, e, opt.Now) }
		item := func(key string) (string, bool) {
			id, ok, err := store.ResolveKey(ctx, tx, key)
			return id, ok && err == nil
		}
		lean := map[string]string{} // lean name -> problem id
		for _, p := range probs {
			if p.lean != "" {
				lean[p.lean] = p.id
			}
		}
		for _, p := range probs {
			// (a) the problem's source cites papers -> paper mentions problem
			text := p.statement
			if refs, ok := p.meta["references"].([]any); ok {
				for _, r := range refs {
					if s, ok := r.(string); ok {
						text += " " + s
					}
				}
			}
			for _, k := range []string{"upstream_url", "source_paper"} {
				if s, ok := p.meta[k].(string); ok {
					text += " " + s
				}
			}
			var keys []string
			for _, a := range ArxivIDs(text) {
				keys = append(keys, "arxiv:"+a)
			}
			for _, d := range DOIs(text) {
				keys = append(keys, "doi:"+d)
			}
			for _, m := range MathOverflowIDs(text) {
				keys = append(keys, "mo:"+m)
			}
			if pid, ok := p.meta["paper_id"].(string); ok && pid != "" {
				keys = append(keys, pid) // open question extracted from this paper
			}
			for _, k := range keys {
				if id, ok := item(k); ok {
					if err := save(model.Edge{Src: id, Dst: p.id, Type: model.EdgeMentions, Weight: 1, Origin: model.OriginCitation}); err != nil {
						return err
					}
				}
			}
			// (b) explicit structure: formal-conjectures variants/parts, Wikipedia nesting
			if p.lean != "" {
				for _, mark := range []string{".variants.", ".parts."} {
					if i := strings.Index(p.lean, mark); i > 0 {
						if main, ok := lean[p.lean[:i]]; ok && main != p.id {
							e := model.Edge{Src: main, Dst: p.id, Type: model.EdgeRelated, Weight: 1, Origin: model.OriginSource}
							if mark == ".parts." {
								e.Type = model.EdgeDependsOn // the main statement needs each of its parts
							}
							if err := save(e); err != nil {
								return err
							}
						}
					}
				}
			}
			if parent, ok := p.meta["parent"].(string); ok && parent != "" {
				if pid, ok, err := store.ResolveProblem(ctx, tx, parent); err == nil && ok && pid != p.id {
					if err := save(model.Edge{Src: pid, Dst: p.id, Type: model.EdgeRelated, Weight: 1, Origin: model.OriginSource}); err != nil {
						return err
					}
				}
			}
		}
		// (c) items naming an Erdős problem or linking a problem's MathOverflow source
		irows, err := tx.QueryContext(ctx, `SELECT id, title, summary, url FROM items
			WHERE title LIKE '%rd%s%' OR summary LIKE '%rd%s%' OR summary LIKE '%erdosproblems%'`)
		if err != nil {
			return err
		}
		type ref struct{ item, prob string }
		var found []ref
		for irows.Next() {
			var id, title, summary, u string
			if err := irows.Scan(&id, &title, &summary, &u); err != nil {
				irows.Close()
				return err
			}
			for _, n := range ErdosNumbers(title + " " + summary + " " + u) {
				found = append(found, ref{id, "erdos:" + strconv.Itoa(n)})
			}
		}
		irows.Close()
		for _, r := range found {
			pid, ok, err := store.ResolveProblem(ctx, tx, r.prob)
			if err != nil {
				return err
			}
			if ok {
				if err := save(model.Edge{Src: r.item, Dst: pid, Type: model.EdgeAddresses, Weight: 1, Origin: model.OriginCitation}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func pageRank(ctx context.Context, st *store.Store, opt Options) (int, error) {
	rows, err := st.DB.QueryContext(ctx, `SELECT id FROM problems ORDER BY id`)
	if err != nil {
		return 0, err
	}
	var nodes []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		nodes = append(nodes, id)
	}
	rows.Close()
	edges, err := st.ProblemEdges(ctx)
	if err != nil {
		return 0, err
	}
	pr := PageRank(nodes, edges, 0.85, 200, 1e-10)
	for k, v := range pr {
		pr[k] = round6(v)
	}
	return len(pr), inTx(ctx, st, func(tx *sql.Tx) error {
		return store.ReplaceScores(ctx, tx, model.OwnerProblem, ScorerPageRank, pr, opt.Now)
	})
}

// momentum counts, per problem, distinct papers published in the last 7 / 30 days that
// address it (best embedding hit >= MinAddress) or are linked by an exact/community/LLM edge;
// plain embedding "mentions" are excluded because a few hub problems collect them en masse.
func momentum(ctx context.Context, st *store.Store, opt Options) (int, int, error) {
	count := func(days int) (map[string]float64, error) {
		since := opt.Now.AddDate(0, 0, -days).Unix()
		rows, err := st.DB.QueryContext(ctx, `SELECT e.dst, COUNT(DISTINCT e.src) FROM edges e
			JOIN items i ON i.id = e.src JOIN problems p ON p.id = e.dst
			WHERE i.kind = 'paper' AND i.published_at >= ? AND i.published_at <= ?
			  AND (e.type = 'addresses' OR e.origin != 'embed')
			GROUP BY e.dst`, since, opt.Now.Unix())
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[string]float64{}
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				return nil, err
			}
			out[id] = float64(n)
		}
		return out, rows.Err()
	}
	m7, err := count(7)
	if err != nil {
		return 0, 0, err
	}
	m30, err := count(30)
	if err != nil {
		return 0, 0, err
	}
	err = inTx(ctx, st, func(tx *sql.Tx) error {
		if err := store.ReplaceScores(ctx, tx, model.OwnerProblem, ScorerMomentum7, m7, opt.Now); err != nil {
			return err
		}
		return store.ReplaceScores(ctx, tx, model.OwnerProblem, ScorerMomentum30, m30, opt.Now)
	})
	return len(m7), len(m30), err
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

func parallel(n int, fn func(i int)) {
	workers := runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	ch := make(chan int, 256)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		ch <- i
	}
	close(ch)
	wg.Wait()
}

func round4(x float32) float64 { return float64(int64(float64(x)*1e4+0.5)) / 1e4 }

func round6(x float64) float64 { return float64(int64(x*1e6+0.5)) / 1e6 }

// Search finds the problems most similar to free text ("idea -> problems" without an LLM).
type Search struct {
	enc Encoder
	ix  *embed.Index
}

// NewSearch loads all problem vectors of vecModel.
func NewSearch(ctx context.Context, st *store.Store, enc Encoder, vecModel string, dim int) (*Search, error) {
	ix := embed.NewIndex(dim)
	if err := st.EachVector(ctx, model.OwnerProblem, vecModel, ix.AddBlob); err != nil {
		return nil, fmt.Errorf("load problem vectors: %w", err)
	}
	return &Search{enc: enc, ix: ix}, nil
}

// Len is the number of indexed problems.
func (s *Search) Len() int { return s.ix.Len() }

// Problems returns the k problems closest to text.
func (s *Search) Problems(text string, k int) []embed.Hit {
	return s.ix.Search(s.enc.Encode(text), k, nil)
}
