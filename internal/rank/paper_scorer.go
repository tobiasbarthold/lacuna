package rank

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"runtime"
	"sync"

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

// paperDoc builds the model input of a paper from its row, summary and vector.
func paperDoc(it *itemRow, summary string, q []int8, scale float32) *PaperDoc {
	d := &PaperDoc{ID: it.ID, Day: paperDay(it), Fields: it.Fields, Cats: ArxivCats(it.Tags), Title: it.Title,
		Summary: summary, License: it.License, Vec: q, Scale: scale}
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

func (p *paperScorer) Score(ctx context.Context, env *Env, items []*itemRow) (map[string]float64, error) {
	all := env.Full || env.PrevScorer != p.name
	out := make(map[string]float64, len(items))
	var targets []*itemRow
	for _, it := range items {
		if v, ok := env.PrevRaw[it.ID]; ok && !all && (paperDay(it) < floorDiv(env.Ref, day)-RescoreDays || !hasSocial(it)) {
			out[it.ID] = v
			continue
		}
		targets = append(targets, it)
	}
	env.Rescored = len(targets)
	if len(targets) == 0 {
		return out, nil
	}
	m, docs, err := p.docs(ctx, env, targets)
	if err != nil {
		return nil, err
	}
	scores := make([]float64, len(docs))
	parallelFor(env.Workers, len(docs), func(i int) {
		scores[i] = round9(m.Score(m.Features(docs[i])))
	})
	for i, it := range targets {
		out[it.ID] = scores[i]
	}
	return out, ctx.Err()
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
	n := 0
	for rows.Next() {
		var id, fields string
		var pub, first int64
		var blob []byte
		if err := rows.Scan(&id, &pub, &first, &fields, &blob); err != nil {
			rows.Close()
			return nil, nil, err
		}
		d := paperDay(&itemRow{Published: pub, FirstSeen: first})
		if d < lo-back || d > hi {
			continue
		}
		q, s, err := decodeInt8(blob)
		if err != nil {
			continue
		}
		var fs []model.Field
		_ = json.Unmarshal([]byte(fields), &fs)
		m.AddCorpus(d, fs, q, s)
		n++
		if isTarget[id] {
			vecs[id], scales[id] = q, s
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	m.Freeze()
	env.Logf("rank: papers: %d to score, corpus %d vectors (days %d..%d)", len(targets), n, lo-back, hi)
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
		docs[i] = paperDoc(it, summary, vecs[it.ID], scales[it.ID])
	}
	return &m, docs, nil
}
