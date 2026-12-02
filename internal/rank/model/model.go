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
	_ "embed"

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

// LoadRanker parses the embedded model. Predictions are raw scores (no transformation);
// missing features are NaN.
func LoadRanker() (*leaves.Ensemble, error) {
	return leaves.LGEnsembleFromReader(bufio.NewReader(bytes.NewReader(RankerText)), false)
}
