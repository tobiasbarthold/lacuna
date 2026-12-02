package rank

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"io/fs"
	"math"
	"strings"

	"github.com/dmitryikh/leaves"

	"github.com/tobiasbarthold/lacuna/internal/model"
	rankmodel "github.com/tobiasbarthold/lacuna/internal/rank/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// Env is what a scorer may use besides the items of its kind.
type Env struct {
	Store *store.Store
	// Ref is the reference time of the run (unix seconds): the latest crawl sighting in the
	// DB, so the same DB always yields the same scores.
	Ref int64
	// Full recomputes everything; otherwise the paper model rescoring is incremental.
	Full bool
	// PrevRaw holds the stored raw scores of the kind; PrevScorer the scorer name that wrote them.
	PrevRaw    map[string]float64
	PrevScorer string
	VecModel   string
	Workers    int
	Logf       func(format string, args ...any)
	// Rescored is set by incremental scorers: how many items were (re)computed.
	Rescored int
	// Corpus is the arXiv reference corpus for the paper model (nil: DB papers only).
	Corpus *corpus.DB
	// Meta collects meta keys a scorer wants stored with its scores (written by Run).
	Meta map[string]string
}

// ItemScorer computes raw impact scores for the items of one kind. Raw scores are only
// compared within the kind; Run turns them into comparable percentiles.
type ItemScorer interface {
	// Name identifies the scorer and its version (stored in meta rank.scorer.<kind>); a change
	// forces incremental scorers to recompute everything.
	Name() string
	Score(ctx context.Context, env *Env, items []*itemRow) (map[string]float64, error)
}

// Registry maps item kinds to scorers.
type Registry map[model.Kind]ItemScorer

// DefaultRegistry returns the shipped scorers: the LightGBM paper model, a LightGBM model
// for every kind with files in internal/rank/model/kinds/<kind>/ (ranker.txt + features.json,
// see KindSpec), and the signals-only formula for every other kind.
func DefaultRegistry() (Registry, error) {
	r := Registry{}
	for k, s := range DefaultSignalsSpecs {
		r[k] = signalsScorer{spec: s}
	}
	pm, err := NewPaperModel()
	if err != nil {
		return nil, err
	}
	r[model.KindPaper] = &paperScorer{m: pm, name: "lgbm:paper/" + digest(rankmodel.RankerText, rankmodel.FeaturesJSON)}
	kinds, err := LoadKindModels(rankmodel.KindsFS, "kinds")
	if err != nil {
		return nil, err
	}
	for k, s := range kinds {
		r[k] = s
	}
	return r, nil
}

func digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// KindSpec is the features.json of a per-kind LightGBM model (e.g. a repo ranker trained on
// GH Archive star histories). Features are computed from the item row and its signal series:
//
//	{"name": "stars_7d", "signal": "gh_stars", "at_days": 7, "transform": "log1p"}
//	    value of the signal at item age <= at_days (last observation in [date, date+at_days]),
//	    age-normalised for younger items like the paper signals (T = at_days); NaN if never observed
//	{"name": "age_days", "builtin": "age_days"}
//	    builtins: age_days (reference time - item date), cross_sources (distinct sources),
//	    title_words, n_fields, field_id (ai=0, math=1, physics=2), has_code (tag has-code), n_tags
//
// transform: "" (identity) or "log1p". The model file is LightGBM text format (version=v3 header).
type KindSpec struct {
	Kind      model.Kind    `json:"kind"`
	ModelFile string        `json:"model_file"`
	Features  []KindFeature `json:"features"`
}

// KindFeature is one feature of a KindSpec.
type KindFeature struct {
	Name      string  `json:"name"`
	Signal    string  `json:"signal,omitempty"`
	AtDays    float64 `json:"at_days,omitempty"`
	Builtin   string  `json:"builtin,omitempty"`
	Transform string  `json:"transform,omitempty"`
}

// LoadKindModels reads <dir>/<kind>/features.json (+ its model file) for every kind directory.
func LoadKindModels(fsys fs.FS, dir string) (map[model.Kind]ItemScorer, error) {
	out := map[model.Kind]ItemScorer{}
	ents, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		specB, err := fs.ReadFile(fsys, dir+"/"+e.Name()+"/features.json")
		if err != nil {
			return nil, err
		}
		var spec KindSpec
		if err := json.Unmarshal(specB, &spec); err != nil {
			return nil, fmt.Errorf("%s/features.json: %w", e.Name(), err)
		}
		if spec.Kind == "" {
			spec.Kind = model.Kind(e.Name())
		}
		if spec.ModelFile == "" {
			spec.ModelFile = "ranker.txt"
		}
		modelB, err := fs.ReadFile(fsys, dir+"/"+e.Name()+"/"+spec.ModelFile)
		if err != nil {
			return nil, err
		}
		s, err := NewKindModel(spec, modelB)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		s.name = "lgbm:" + string(spec.Kind) + "/" + digest(modelB, specB)
		out[spec.Kind] = s
	}
	return out, nil
}

// KindModel scores the items of one kind with a LightGBM model described by a KindSpec.
type KindModel struct {
	spec  KindSpec
	m     *leaves.Ensemble
	name  string
	field map[model.Field]float64
}

// NewKindModel parses a LightGBM text model for spec.
func NewKindModel(spec KindSpec, modelText []byte) (*KindModel, error) {
	m, err := leaves.LGEnsembleFromReader(bufio.NewReader(bytes.NewReader(modelText)), false)
	if err != nil {
		return nil, err
	}
	if m.NFeatures() != len(spec.Features) {
		return nil, fmt.Errorf("model has %d features, spec lists %d", m.NFeatures(), len(spec.Features))
	}
	for _, f := range spec.Features {
		if f.Signal == "" && f.Builtin == "" {
			return nil, fmt.Errorf("feature %q: neither signal nor builtin", f.Name)
		}
		switch f.Builtin {
		case "", "age_days", "cross_sources", "title_words", "n_fields", "field_id", "has_code", "n_tags":
		default:
			return nil, fmt.Errorf("feature %q: unknown builtin %q", f.Name, f.Builtin)
		}
	}
	return &KindModel{spec: spec, m: m, name: "lgbm:" + string(spec.Kind) + "/" + digest(modelText),
		field: map[model.Field]float64{model.FieldAI: 0, model.FieldMath: 1, model.FieldPhysics: 2}}, nil
}

// Name implements ItemScorer.
func (k *KindModel) Name() string { return k.name }

// Features returns the feature row of an item at reference time ref.
func (k *KindModel) Features(it *itemRow, ref int64) []float64 {
	x := make([]float64, len(k.spec.Features))
	date := it.Date()
	for i, f := range k.spec.Features {
		v := math.NaN()
		switch f.Builtin {
		case "age_days":
			v = math.Max(0, float64(ref-date)/day)
		case "cross_sources":
			v = float64(it.nSources())
		case "title_words":
			v = float64(len(strings.Fields(it.Title)))
		case "n_fields":
			v = float64(len(it.Fields))
		case "field_id":
			if fv, ok := k.field[it.PrimaryField()]; ok {
				v = fv
			}
		case "has_code":
			v = 0
			for _, t := range it.Tags {
				if t == "has-code" {
					v = 1
				}
			}
		case "n_tags":
			v = float64(len(it.Tags))
		case "":
			ser := it.Signals[f.Signal]
			limit := date + int64(f.AtDays*day)
			for j := len(ser) - 1; j >= 0; j-- {
				if ser[j].at <= limit {
					v = math.Max(0, ageNormalise(ser[j].value, ser[j].at-date, f.AtDays))
					break
				}
			}
		}
		if f.Transform == "log1p" && !math.IsNaN(v) {
			v = math.Log1p(v)
		}
		x[i] = v
	}
	return x
}

// Score implements ItemScorer.
func (k *KindModel) Score(_ context.Context, env *Env, items []*itemRow) (map[string]float64, error) {
	out := make(map[string]float64, len(items))
	for _, it := range items {
		out[it.ID] = round9(k.m.PredictSingle(k.Features(it, env.Ref), 0))
	}
	return out, nil
}
