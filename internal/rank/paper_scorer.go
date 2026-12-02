package rank

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync"

	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// RescoreDays is how long after publication a paper's model score is recomputed on every run
// (its day-1 signals can still change during the 7-day observation window + 1 day of slack).
const RescoreDays = 10

// paperScorer runs the LightGBM paper model incrementally: papers without a stored score,
// papers published in the last RescoreDays days that were seen on HN or HF Daily Papers (the
// only inputs that change after a paper is first scored: every other feature looks at strictly
// earlier days), or all papers when the model changed / Full.
type paperScorer struct {
	m    *PaperModel
	name string
}

func (p *paperScorer) Name() string { return p.name }

// hasSocial reports whether a paper has day-1 social sightings (HN, HF Daily Papers).
func hasSocial(it *itemRow) bool {
	_, hn := it.sourceSeen("hn")
	_, hf := it.sourceSeen("hf-papers")
	return hn || hf
}

func paperDay(it *itemRow) int64 {
	t := it.Published
	if t <= 0 {
		t = it.FirstSeen
	}
	return floorDiv(t, day)
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// decodeInt8 returns the int8 codes and scale of a vector blob (float16 blobs are quantized).
func decodeInt8(b []byte) ([]int8, float32, error) {
	if len(b) >= 5 && b[0] == 0x01 {
		s := math.Float32frombits(binary.LittleEndian.Uint32(b[1:]))
		q := make([]int8, len(b)-5)
		for i := range q {
			q[i] = int8(b[5+i])
		}
		return q, s, nil
	}
	v, err := embed.DecodeVector(b)
	if err != nil {
		return nil, 0, err
	}
	q, s := embed.Quantize(v)
	return q, s, nil
}

// paperDoc builds the model input of a paper from its row, summary and vector; v1Day > 0 is
// the paper's v1 day from the arXiv corpus (the training feature day), else the feed date.
func paperDoc(it *itemRow, summary string, q []int8, scale float32, v1Day int64) *PaperDoc {
	d := &PaperDoc{ID: it.ID, Day: paperDay(it), Fields: it.Fields, Cats: ArxivCats(it.Tags), Title: it.Title,
		Summary: summary, License: it.License, Vec: q, Scale: scale}
	if v1Day > 0 && v1Day <= d.Day {
		d.Day = v1Day // signal windows start there too, as in training
	}
	t0 := d.Day * day
	if seen, ok := it.sourceSeen("hn"); ok && seen < t0+8*day {
		d.HN = true
		if o, ok := valueAt(it.Signals["hn_points"], t0, 7); ok {
			d.HNPoints = math.Max(0, ageNormalise(o.value, o.at-t0, 1))
		}
		if o, ok := valueAt(it.Signals["hn_comments"], t0, 7); ok {
			d.HNComments = math.Max(0, ageNormalise(o.value, o.at-t0, 1))
		}
	}
	if seen, ok := it.sourceSeen("hf-papers"); ok && seen < t0+8*day {
		d.HF = true
		if o, ok := valueAt(it.Signals["hf_upvotes"], t0, 7); ok {
			d.HFUpvotes = math.Max(0, ageNormalise(o.value, o.at-t0, 2))
		}
		for _, t := range it.Tags {
			if t == "has-code" {
				d.HFCode = true
			}
		}
	}
	return d
}

// MetaCorpusCover stores the corpus coverage ("from,through" unix days) the paper scores were
// computed with; papers whose window was not covered then are rescored when it grows.
const MetaCorpusCover = "rank.corpus_cover"

// MetaPaperFeatureStats stores quantiles of the corpus-dependent features of the papers scored
// in the last run (per field, covered windows only), to compare with training
// (pipeline/results/corpus_feature_stats.json, docs/ranking.md §10).
const MetaPaperFeatureStats = "rank.paper_feature_stats"

// noCover is the coverage of a run before any corpus: nothing covered.
var noCover = corpus.Coverage{From: 1 << 40, Through: -(1 << 40)}

func parseCover(s string) corpus.Coverage {
	var c corpus.Coverage
	if _, err := fmt.Sscanf(s, "%d,%d", &c.From, &c.Through); err != nil {
		return noCover
	}
	return c
}

// coverage is the range of days the run's corpus holds completely: the corpus file's, else
// everything from the DB's first paper day (a locally crawled DB has no older papers).
func (p *paperScorer) coverage(ctx context.Context, env *Env, items []*itemRow) (corpus.Coverage, error) {
	if env.Corpus != nil {
		return env.Corpus.Coverage(ctx)
	}
	first := int64(math.MaxInt64)
	for _, it := range items {
		first = min(first, paperDay(it))
	}
	if first == math.MaxInt64 {
		return noCover, nil
	}
	return corpus.Coverage{From: first, Through: 1 << 40}, nil
}

func (p *paperScorer) Score(ctx context.Context, env *Env, items []*itemRow) (map[string]float64, error) {
	all := env.Full || env.PrevScorer != p.name
	cov, err := p.coverage(ctx, env, items)
	if err != nil {
		return nil, err
	}
	prevCov := noCover
	if v, err := env.Store.GetMeta(ctx, MetaCorpusCover); err != nil {
		return nil, err
	} else if v != "" {
		prevCov = parseCover(v)
	}
	grew := cov.From < prevCov.From || cov.Through > prevCov.Through
	c := p.m.Spec.Constants
	back := max(c.NoveltyWindowDays, c.GrowthBaseDays) + AnnounceSlackDays
	out := make(map[string]float64, len(items))
	var targets []*itemRow
	for _, it := range items {
		d := paperDay(it)
		recent := d >= floorDiv(env.Ref, day)-RescoreDays && hasSocial(it)
		windowGrew := grew && !prevCov.Covers(d-back, d)
		if v, ok := env.PrevRaw[it.ID]; ok && !all && !recent && !windowGrew {
			out[it.ID] = v
			continue
		}
		targets = append(targets, it)
	}
	env.Rescored = len(targets)
	env.Meta[MetaCorpusCover] = fmt.Sprintf("%d,%d", cov.From, cov.Through)
	if len(targets) == 0 {
		return out, nil
	}
	m, docs, err := p.docs(ctx, env, targets)
	if err != nil {
		return nil, err
	}
	m.Cover = &cov
	xs := make([][]float64, len(docs))
	scores := make([]float64, len(docs))
	parallelFor(env.Workers, len(docs), func(i int) {
		xs[i] = m.Features(docs[i])
		scores[i] = round9(m.Score(xs[i]))
	})
	for i, it := range targets {
		out[it.ID] = scores[i]
	}
	if js := featureStats(m, docs, xs, cov); js != "" {
		env.Meta[MetaPaperFeatureStats] = js
		env.Logf("rank: paper feature quantiles (covered windows): %s", js)
	}
	return out, ctx.Err()
}

// AnnounceSlackDays: a paper's v1 day (the feature day) lies up to a few days before its
// announcement day (paperDay); windows are widened by this much when only the latter is known.
const AnnounceSlackDays = 5

// featureStats summarises the corpus-dependent features of the scored papers whose window
// was (mostly) covered: per primary field n and the 5/25/50/75/95 % quantiles (JSON; "" if none).
func featureStats(m *PaperModel, docs []*PaperDoc, xs [][]float64, cov corpus.Coverage) string {
	c := m.Spec.Constants
	back := max(c.NoveltyWindowDays, c.GrowthBaseDays)
	names := []string{"novelty", "topic_growth", "topic_share", "cluster_rate"}
	idx := map[string]int{}
	for i, n := range m.Names() {
		idx[n] = i
	}
	vals := map[model.Field]map[string][]float64{}
	n := map[model.Field]int{}
	for i, d := range docs {
		if len(d.Vec) == 0 || !cov.CoversMostly(d.Day-back, d.Day) {
			continue
		}
		f := d.PrimaryField()
		if vals[f] == nil {
			vals[f] = map[string][]float64{}
		}
		n[f]++
		for _, name := range names {
			if v := xs[i][idx[name]]; !math.IsNaN(v) {
				vals[f][name] = append(vals[f][name], v)
			}
		}
	}
	if len(n) == 0 {
		return ""
	}
	out := map[string]any{}
	for f, byName := range vals {
		e := map[string]any{"papers": n[f]}
		for name, v := range byName {
			sort.Float64s(v)
			q := make([]float64, 0, 5)
			for _, p := range []float64{0.05, 0.25, 0.5, 0.75, 0.95} {
				q = append(q, math.Round(v[int(p*float64(len(v)-1)+0.5)]*1e4)/1e4)
			}
			e[name] = q
		}
		out[string(f)] = e
	}
	js, _ := json.Marshal(out)
	return string(js)
}

// parallelFor runs fn(0..n-1) on workers goroutines (<= 0: GOMAXPROCS).
func parallelFor(workers, n int, fn func(i int)) {
	if workers <= 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

// docs loads the corpus (paper vectors in the look-back window of the targets) into a fresh
// copy of the model and builds the targets' inputs.
func (p *paperScorer) docs(ctx context.Context, env *Env, targets []*itemRow) (*PaperModel, []*PaperDoc, error) {
	lo, hi := int64(math.MaxInt64), int64(math.MinInt64)
	for _, it := range targets {
		d := paperDay(it)
		lo, hi = min(lo, d), max(hi, d)
	}
	c := p.m.Spec.Constants
	back := max(c.NoveltyWindowDays, c.GrowthBaseDays)
	// Corpus: every paper with a vector in the look-back window of the targets.
	m := *p.m // fresh corpus per run (the spec/ranker are shared, read-only)
	m.byField = map[model.Field][]corpusDoc{}
	m.frozen = false
	vecs := map[string][]int8{}
	scales := map[string]float32{}
	isTarget := map[string]bool{}
	for _, it := range targets {
		isTarget[it.ID] = true
	}
	rows, err := env.Store.DB.QueryContext(ctx, `SELECT i.id, i.published_at, i.first_seen_at, i.fields, v.blob
		FROM items i JOIN vectors v ON v.owner_kind = 'item' AND v.owner_id = i.id AND v.model = ?
		WHERE i.kind = 'paper' ORDER BY i.id`, env.VecModel)
	if err != nil {
		return nil, nil, err
	}
	type dbDoc struct {
		day    int64
		fields []model.Field
		q      []int8
		s      float32
	}
	dbDocs := map[string]dbDoc{}
	for rows.Next() {
		var id, fields string
		var pub, first int64
		var blob []byte
		if err := rows.Scan(&id, &pub, &first, &fields, &blob); err != nil {
			rows.Close()
			return nil, nil, err
		}
		d := paperDay(&itemRow{Published: pub, FirstSeen: first})
		if d < lo-back-AnnounceSlackDays || d > hi {
			continue
		}
		q, s, err := decodeInt8(blob)
		if err != nil {
			continue
		}
		var fs []model.Field
		_ = json.Unmarshal([]byte(fields), &fs)
		dbDocs[id] = dbDoc{day: d, fields: fs, q: q, s: s}
		if isTarget[id] {
			vecs[id], scales[id] = q, s
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// The arXiv reference corpus (v1 days, all papers of the categories, as in training);
	// it replaces the DB rows of the same papers and gives the targets their v1 day.
	v1 := map[string]int64{}
	nc := 0
	if env.Corpus != nil {
		inDB := map[string]bool{}
		for id := range dbDocs {
			inDB[id] = true
		}
		err := env.Corpus.Range(ctx, env.VecModel, lo-back-AnnounceSlackDays, hi, func(cp corpus.Paper) error {
			q, s, err := decodeInt8(cp.Blob)
			if err != nil {
				return nil
			}
			delete(dbDocs, cp.ID)
			if isTarget[cp.ID] {
				v1[cp.ID] = cp.Day
			}
			m.AddCorpus(cp.Day, cp.Fields, q, s)
			nc++
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	for _, d := range dbDocs {
		m.AddCorpus(d.day, d.fields, d.q, d.s)
	}
	m.Freeze()
	env.Logf("rank: papers: %d to score, corpus %d DB + %d arXiv-corpus vectors (days %d..%d)", len(targets), len(dbDocs), nc, lo-back, hi)
	docs := make([]*PaperDoc, len(targets))
	stmt, err := env.Store.DB.PrepareContext(ctx, `SELECT summary FROM items WHERE id = ?`)
	if err != nil {
		return nil, nil, err
	}
	defer stmt.Close()
	for i, it := range targets {
		var summary string
		if err := stmt.QueryRowContext(ctx, it.ID).Scan(&summary); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
		docs[i] = paperDoc(it, summary, vecs[it.ID], scales[it.ID], v1[it.ID])
	}
	return &m, docs, nil
}
