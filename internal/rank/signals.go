package rank

import (
	"context"
	"math"
	"sort"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// SignalTerm is one weighted signal of a signals-only formula.
type SignalTerm struct {
	Name   string  // signal name in the signals table, e.g. gh_stars
	Weight float64 // weight of the normalised value
	// TDays is the signal's maturity time: values observed at item age a < T are divided by
	// min(1, a/T) (a floored at T/4). 0 = no age normalisation (rates, trending scores).
	TDays float64
}

// SignalsSpec is the signals-only formula of one kind (docs/ranking.md "Go inference"):
//
//	raw = sum_s w_s * log1p(v_s) / log1p(scale_s) + CrossWeight * (sources - 1)
//
// v_s is the latest observed value (age-normalised), scale_s the 99th percentile of v_s over
// all items of the kind with v_s > 0 (DefaultScale when fewer than 10 such items exist).
type SignalsSpec struct {
	Kind        model.Kind
	Terms       []SignalTerm
	CrossWeight float64
}

// DefaultScale is the normalisation scale of a signal seen on fewer than 10 items.
const DefaultScale = 100.0

// DefaultSignalsSpecs are the documented priors per kind (no historic labels exist for these
// kinds yet: docs/ranking.md §5, §6).
var DefaultSignalsSpecs = map[model.Kind]SignalsSpec{
	model.KindRepo: {Kind: model.KindRepo, CrossWeight: 0.5, Terms: []SignalTerm{
		{Name: "gh_star_velocity", Weight: 2}, {Name: "gh_stars", Weight: 1, TDays: 7},
		{Name: "gh_stars_today", Weight: 1.5}, {Name: "gh_forks", Weight: 0.5, TDays: 7},
		{Name: "hn_points", Weight: 1, TDays: 1}}},
	model.KindModel: {Kind: model.KindModel, CrossWeight: 0.5, Terms: []SignalTerm{
		{Name: "hf_trending", Weight: 2}, {Name: "hf_likes", Weight: 1.5, TDays: 7},
		{Name: "hf_downloads", Weight: 1, TDays: 30}, {Name: "hn_points", Weight: 1, TDays: 1}}},
	model.KindPost: {Kind: model.KindPost, CrossWeight: 0.5, Terms: []SignalTerm{
		{Name: "hn_points", Weight: 2, TDays: 1}, {Name: "hn_comments", Weight: 1, TDays: 1}}},
	model.KindArticle: {Kind: model.KindArticle, CrossWeight: 1, Terms: []SignalTerm{
		{Name: "hn_points", Weight: 2, TDays: 1}, {Name: "hn_comments", Weight: 1, TDays: 1}}},
	model.KindQuestion: {Kind: model.KindQuestion, CrossWeight: 0.5, Terms: []SignalTerm{
		{Name: "mo_score", Weight: 2, TDays: 2}, {Name: "mo_views", Weight: 1, TDays: 2},
		{Name: "mo_answers", Weight: 0.5, TDays: 2}}},
	// Papers are scored by the LightGBM model; this formula is the fallback when the model
	// cannot be loaded (and documents the signals-only baseline of the backtest, §4).
	model.KindPaper: {Kind: model.KindPaper, CrossWeight: 0.5, Terms: []SignalTerm{
		{Name: "hn_points", Weight: 3, TDays: 1}, {Name: "hf_upvotes", Weight: 3, TDays: 2},
		{Name: "citations", Weight: 1, TDays: 30}}},
}

// signalsScorer implements a SignalsSpec.
type signalsScorer struct{ spec SignalsSpec }

func (s signalsScorer) Name() string { return "signals:" + string(s.spec.Kind) + "/v1" }

// latest returns the latest age-normalised value of a signal.
func latest(it *itemRow, t SignalTerm) (float64, bool) {
	ser := it.Signals[t.Name]
	if len(ser) == 0 {
		return 0, false
	}
	o := ser[len(ser)-1]
	ref := it.Published
	if ref <= 0 {
		ref = it.FirstSeen
	}
	return math.Max(0, ageNormalise(o.value, o.at-ref, t.TDays)), true
}

func (s signalsScorer) Score(_ context.Context, _ *Env, items []*itemRow) (map[string]float64, error) {
	scales := make([]float64, len(s.spec.Terms))
	for j, t := range s.spec.Terms {
		var vs []float64
		for _, it := range items {
			if v, ok := latest(it, t); ok && v > 0 {
				vs = append(vs, v)
			}
		}
		scales[j] = DefaultScale
		if len(vs) >= 10 {
			scales[j] = math.Max(quantile(vs, 0.99), 1)
		}
	}
	out := make(map[string]float64, len(items))
	for _, it := range items {
		raw := s.spec.CrossWeight * float64(it.nSources()-1)
		for j, t := range s.spec.Terms {
			if v, ok := latest(it, t); ok {
				raw += t.Weight * math.Log1p(v) / math.Log1p(scales[j])
			}
		}
		out[it.ID] = round9(raw)
	}
	return out, nil
}

// quantile is numpy's default (linear) percentile of xs at q in [0, 1].
func quantile(xs []float64, q float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	if len(s) == 0 {
		return math.NaN()
	}
	pos := q * float64(len(s)-1)
	i := int(math.Floor(pos))
	if i >= len(s)-1 {
		return s[len(s)-1]
	}
	f := pos - float64(i)
	return s[i] + (s[i+1]-s[i])*f
}

// round9 rounds to 9 decimals so stored scores are byte-identical across platforms
// (FMA differences between amd64 and arm64 stay below that).
func round9(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	return math.Round(x*1e9) / 1e9
}
