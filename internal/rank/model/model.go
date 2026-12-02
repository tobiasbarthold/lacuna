// Package rankmodel embeds the trained LightGBM ranker and its feature specification.
//
// The files are produced by pipeline/backtest.py (see pipeline/README.md and docs/ranking.md):
// ranker.txt is a LightGBM text model (lambdarank, raw scores), features.json lists the
// ordered feature names, their definitions and all normalisation constants, and
// testvectors.json holds feature rows with the scores Python computed for parity tests.
package rankmodel

import (
	"bufio"
	"bytes"
	"embed"

	"github.com/dmitryikh/leaves"
)

// RankerText is the LightGBM text model.
//
//go:embed ranker.txt
var RankerText []byte

// FeaturesJSON is the feature specification (ordered names, definitions, constants).
//
//go:embed features.json
var FeaturesJSON []byte

// CorpusFallbackJSON holds per-field training medians of the corpus-dependent features
// (pipeline/corpus_stats.py), used when a paper's 90-day corpus window is not covered.
//
//go:embed corpus_fallback.json
var CorpusFallbackJSON []byte

// KindsFS holds optional per-kind models: kinds/<kind>/features.json (rank.KindSpec) and the
// LightGBM text model it names. Kinds without a directory use the signals-only formula.
//
//go:embed all:kinds
var KindsFS embed.FS

// LoadRanker parses the embedded model. Predictions are raw scores (no transformation);
// missing features are NaN.
func LoadRanker() (*leaves.Ensemble, error) {
	return leaves.LGEnsembleFromReader(bufio.NewReader(bytes.NewReader(RankerText)), false)
}
