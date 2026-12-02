// Package rank computes Lacuna's global rankings from the store: LightGBM inference for papers
// (features exactly as pipeline/features.py, spec in internal/rank/model/features.json),
// signals-only scores for the other kinds, comparable impact percentiles, Top/New views and the
// open-problem score (Go port of pipeline/problems.py). See docs/ranking.md.
package rank

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/dmitryikh/leaves"

	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	rankmodel "github.com/tobiasbarthold/lacuna/internal/rank/model"
)

// Spec is internal/rank/model/features.json (written by pipeline/backtest.py).
type Spec struct {
	Version               int    `json:"version"`
	Encoder               string `json:"encoder"`
	ObservationWindowDays int    `json:"observation_window_days"`
	Features              []struct {
		Name       string `json:"name"`
		Definition string `json:"definition"`
	} `json:"features"`
	Constants struct {
		HNScale           float64            `json:"hn_scale"`
		HNCommentsScale   float64            `json:"hn_comments_scale"`
		HFScale           float64            `json:"hf_scale"`
		Fields            []string           `json:"fields"`
		LicenseCodes      map[string]int     `json:"license_codes"`
		LicenseOther      int                `json:"license_other"`
		NoveltyWindowDays int64              `json:"novelty_window_days"`
		GrowthRecentDays  int64              `json:"growth_recent_days"`
		GrowthBaseDays    int64              `json:"growth_base_days"`
		CatRate           map[string]float64 `json:"cat_rate"`
		CatRateDefault    float64            `json:"cat_rate_default"`
		ClusterRate       []float64          `json:"cluster_rate"`
		Centroids         [][]float64        `json:"centroids"`
		PCAMean           []float64          `json:"pca_mean"`
		PCAComponents     [][]float64        `json:"pca_components"`
	} `json:"constants"`
	ModelFile string `json:"model_file"`
}

// Names returns the ordered feature names.
func (s *Spec) Names() []string {
	out := make([]string, len(s.Features))
	for i, f := range s.Features {
		out[i] = f.Name
	}
	return out
}

// hfStartDay is the first Hugging Face Daily Papers listing (2023-05-04) as a unix day;
// hf_upvotes is NaN for papers before it (as in training).
const hfStartDay = 19481

// licenseURLs maps Lacuna licence ids to the arXiv licence URLs of features.json.
var licenseURLs = map[model.License]string{
	model.LicenseArxivNonExcl: "http://arxiv.org/licenses/nonexclusive-distrib/1.0/",
	model.LicenseCCBY:         "http://creativecommons.org/licenses/by/4.0/",
	model.LicenseCCBYSA:       "http://creativecommons.org/licenses/by-sa/4.0/",
	model.LicenseCC0:          "http://creativecommons.org/publicdomain/zero/1.0/",
	"CC-BY-NC-SA-4.0":         "http://creativecommons.org/licenses/by-nc-sa/4.0/",
	"CC-BY-NC-ND-4.0":         "http://creativecommons.org/licenses/by-nc-nd/4.0/",
}

// PaperDoc is one paper to featurise: text, categories and the day-1 signals as the
// training data defines them (max HN points/comments of stories posted <= 7 days after v1,
// max HF Daily Papers upvotes of listings <= 7 days after v1).
type PaperDoc struct {
	ID      string
	Day     int64 // unix day of the v1 / announcement date (UTC)
	Fields  []model.Field
	Cats    []string // arXiv categories, primary first (may be empty for non-arXiv-RSS papers)
	Title   string
	Summary string
	License model.License
	// Vec is the doc embedding (title + ". " + abstract, same encoder as features.json); nil = missing.
	Vec        []int8
	Scale      float32
	HN         bool
	HNPoints   float64
	HNComments float64
	HF         bool
	HFUpvotes  float64
	HFCode     bool // HF lists a GitHub repo
}

// PrimaryField is the query field of the paper: the primary category's field, else the first
// mapped field of the cross-lists, else the first item field (papers without categories).
func (p *PaperDoc) PrimaryField() model.Field {
	if len(p.Cats) > 0 {
		if fs := feed.ArxivFields(p.Cats[:1]); len(fs) > 0 {
			return fs[0]
		}
		if fs := feed.ArxivFields(p.Cats); len(fs) > 0 {
			return fs[0]
		}
	}
	if len(p.Fields) > 0 {
		return p.Fields[0]
	}
	return model.FieldAI
}

// corpusDoc is a reference paper for novelty and topic counts.
type corpusDoc struct {
	day     int64
	q       []int8
	scale   float32
	cluster int
}

// PaperModel extracts the 34 features of features.json and scores them with the embedded
// LightGBM ranker. Corpus papers (with vectors) are added first; Features then only looks at
// corpus papers strictly before the target's day.
type PaperModel struct {
	Spec     Spec
	ranker   *leaves.Ensemble
	names    []string
	cents    [][]float64
	byField  map[model.Field][]corpusDoc // sorted by day after Freeze
	clusterD map[model.Field][][]int64   // per field, per cluster (+1 for all): sorted days
	frozen   bool
	// Cover, when set, is the range of days the corpus holds completely. A paper whose 90-day
	// window is not covered gets its field's training medians for novelty, topic_growth and
	// topic_share (fallback) instead of values from a partial window (review I3).
	Cover    *corpus.Coverage
	fallback map[model.Field]map[string]float64
}

// NewPaperModel loads the embedded spec and ranker.
func NewPaperModel() (*PaperModel, error) {
	var s Spec
	if err := json.Unmarshal(rankmodel.FeaturesJSON, &s); err != nil {
		return nil, fmt.Errorf("features.json: %w", err)
	}
	r, err := rankmodel.LoadRanker()
	if err != nil {
		return nil, fmt.Errorf("ranker: %w", err)
	}
	if r.NFeatures() != len(s.Features) {
		return nil, fmt.Errorf("ranker has %d features, features.json lists %d", r.NFeatures(), len(s.Features))
	}
	var fb struct {
		Fields map[model.Field]map[string]float64 `json:"fields"`
	}
	if err := json.Unmarshal(rankmodel.CorpusFallbackJSON, &fb); err != nil {
		return nil, fmt.Errorf("corpus_fallback.json: %w", err)
	}
	m := &PaperModel{Spec: s, ranker: r, names: s.Names(), cents: s.Constants.Centroids,
		byField: map[model.Field][]corpusDoc{}, fallback: fb.Fields}
	return m, nil
}

// Names returns the ordered feature names.
func (m *PaperModel) Names() []string { return m.names }

// cluster returns the nearest centroid of a quantized unit vector (max dot product).
func (m *PaperModel) cluster(q []int8, scale float32) int {
	best, bi := math.Inf(-1), 0
	for k, c := range m.cents {
		var d float64
		for i, x := range q {
			d += float64(float32(x)*scale) * c[i]
		}
		if d > best {
			best, bi = d, k
		}
	}
	return bi
}

// AddCorpus adds a reference paper (every DB paper with a vector, by its fields).
func (m *PaperModel) AddCorpus(day int64, fields []model.Field, q []int8, scale float32) {
	if len(q) == 0 {
		return
	}
	d := corpusDoc{day: day, q: q, scale: scale, cluster: m.cluster(q, scale)}
	for _, f := range fields {
		m.byField[f] = append(m.byField[f], d)
	}
	m.frozen = false
}

// Freeze sorts the corpus; called automatically by Features.
func (m *PaperModel) Freeze() {
	if m.frozen {
		return
	}
	k := len(m.cents)
	m.clusterD = map[model.Field][][]int64{}
	for f, docs := range m.byField {
		sort.SliceStable(docs, func(i, j int) bool { return docs[i].day < docs[j].day })
		cd := make([][]int64, k+1)
		for _, d := range docs {
			cd[d.cluster] = append(cd[d.cluster], d.day)
			cd[k] = append(cd[k], d.day)
		}
		m.clusterD[f] = cd
	}
	m.frozen = true
}

// countRange returns how many sorted days fall in [a, b).
func countRange(days []int64, a, b int64) float64 {
	i := sort.Search(len(days), func(i int) bool { return days[i] >= a })
	j := sort.Search(len(days), func(i int) bool { return days[i] >= b })
	return float64(j - i)
}

func dotInt8(a, b []int8) int32 {
	var s int32
	b = b[:len(a)]
	for i, x := range a {
		s += int32(x) * int32(b[i])
	}
	return s
}

// Features returns the feature row of p (NaN = missing).
func (m *PaperModel) Features(p *PaperDoc) []float64 {
	m.Freeze()
	c := &m.Spec.Constants
	x := make([]float64, len(m.names))
	pf := p.PrimaryField()
	hfv := 0.0
	if p.HF {
		hfv = p.HFUpvotes
	}
	if p.Day < hfStartDay {
		hfv = math.NaN()
	}
	hnp, hnc := 0.0, 0.0
	if p.HN {
		hnp, hnc = p.HNPoints, p.HNComments
	}
	cross := 1.0
	if p.HN {
		cross++
	}
	if p.HF {
		cross++
	}
	code := 0.0
	if strings.Contains(strings.ToLower(p.Summary), "github.com") || p.HF && p.HFCode {
		code = 1
	}
	nCats := float64(len(p.Cats))
	nFields := float64(len(feed.ArxivFields(p.Cats)))
	if len(p.Cats) == 0 { // non-arXiv-RSS paper (HN/HF/INSPIRE only): no categories known
		nCats, nFields = 1, float64(max(1, len(p.Fields)))
	}
	lic := c.LicenseOther
	if u, ok := licenseURLs[p.License]; ok {
		if v, ok := c.LicenseCodes[u]; ok {
			lic = v
		}
	}
	catRate := c.CatRateDefault
	if len(p.Cats) > 0 {
		if v, ok := c.CatRate[p.Cats[0]]; ok {
			catRate = v
		}
	}
	words := strings.Fields(p.Summary)
	nums := 0
	for _, w := range words {
		if strings.IndexFunc(w, unicode.IsDigit) >= 0 {
			nums++
		}
	}
	colon := 0.0
	if strings.Contains(p.Title, ":") {
		colon = 1
	}
	fieldID := 0.0
	for i, f := range c.Fields {
		if model.Field(f) == pf {
			fieldID = float64(i)
		}
	}
	vals := map[string]float64{
		"hn_points":        math.Log1p(hnp) / math.Log1p(c.HNScale),
		"hn_comments":      math.Log1p(hnc) / math.Log1p(c.HNCommentsScale),
		"hf_upvotes":       math.Log1p(hfv) / math.Log1p(c.HFScale),
		"cross_sources":    cross,
		"has_code":         code,
		"n_categories":     nCats,
		"n_fields":         nFields,
		"field_id":         fieldID,
		"license_code":     float64(lic),
		"title_words":      float64(len(strings.Fields(p.Title))),
		"abstract_words":   float64(len(words)),
		"title_colon":      colon,
		"abstract_numbers": float64(nums),
		"cat_rate":         catRate,
		"novelty":          math.NaN(),
		"cluster_rate":     math.NaN(),
		"topic_growth":     math.NaN(),
		"topic_share":      math.NaN(),
	}
	var pcs []float64
	back := max(c.NoveltyWindowDays, c.GrowthBaseDays)
	if len(p.Vec) > 0 && m.Cover != nil && !m.Cover.CoversMostly(p.Day-back, p.Day) {
		fb := m.fallback[pf]
		vals["cluster_rate"] = c.ClusterRate[m.cluster(p.Vec, p.Scale)]
		for _, n := range []string{"novelty", "topic_growth", "topic_share"} {
			if v, ok := fb[n]; ok {
				vals[n] = v
			}
		}
		pcs = m.pcs(p)
	} else if len(p.Vec) > 0 {
		docs := m.byField[pf]
		d := p.Day
		lo := sort.Search(len(docs), func(i int) bool { return docs[i].day >= d-c.NoveltyWindowDays })
		hi := sort.Search(len(docs), func(i int) bool { return docs[i].day >= d })
		if hi > lo {
			best := math.Inf(-1)
			for _, r := range docs[lo:hi] {
				if s := float64(dotInt8(p.Vec, r.q)) * float64(p.Scale) * float64(r.scale); s > best {
					best = s
				}
			}
			vals["novelty"] = 1 - best
		}
		cl := m.cluster(p.Vec, p.Scale)
		vals["cluster_rate"] = c.ClusterRate[cl]
		k := len(m.cents)
		var n30, nold, N30, Nold float64
		if cd := m.clusterD[pf]; cd != nil {
			a, b := d-c.GrowthBaseDays, d-c.GrowthRecentDays
			n30, nold = countRange(cd[cl], b, d), countRange(cd[cl], a, b)
			N30, Nold = countRange(cd[k], b, d), countRange(cd[k], a, b)
		}
		vals["topic_growth"] = math.Log((n30+1)/(nold/2+1)) - math.Log((N30+1)/(Nold/2+1))
		vals["topic_share"] = math.Log((n30 + 1) / (N30 + 1))
		pcs = m.pcs(p)
	}
	for i, n := range m.names {
		if v, ok := vals[n]; ok {
			x[i] = v
			continue
		}
		var j int
		if _, err := fmt.Sscanf(n, "emb_pc%d", &j); err == nil && j >= 1 {
			if pcs != nil && j <= len(pcs) {
				x[i] = pcs[j-1]
			} else {
				x[i] = math.NaN()
			}
			continue
		}
		x[i] = math.NaN() // unknown feature name: missing
	}
	return x
}

// pcs projects the paper's vector on the PCA components (nil without components).
func (m *PaperModel) pcs(p *PaperDoc) []float64 {
	c := &m.Spec.Constants
	if len(c.PCAComponents) == 0 {
		return nil
	}
	pcs := make([]float64, len(c.PCAComponents))
	for j, comp := range c.PCAComponents {
		var s float64
		for i, q := range p.Vec {
			s += (float64(float32(q)*p.Scale) - c.PCAMean[i]) * comp[i]
		}
		pcs[j] = s
	}
	return pcs
}

// Score returns the raw LightGBM score of a feature row.
func (m *PaperModel) Score(x []float64) float64 { return m.ranker.PredictSingle(x, 0) }
