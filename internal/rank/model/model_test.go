package rankmodel

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type spec struct {
	Features []struct {
		Name string `json:"name"`
	} `json:"features"`
}

type vectors struct {
	FeatureNames []string     `json:"feature_names"`
	Rows         [][]*float64 `json:"rows"`
	Scores       []float64    `json:"scores"`
	Tolerance    float64      `json:"tolerance"`
}

// TestRankerParity loads ranker.txt with leaves (offline, file only) and checks that the
// scores match the Python LightGBM scores in testvectors.json.
func TestRankerParity(t *testing.T) {
	m, err := LoadRanker()
	if err != nil {
		t.Fatalf("load ranker: %v", err)
	}
	var s spec
	if err := json.Unmarshal(FeaturesJSON, &s); err != nil {
		t.Fatalf("features.json: %v", err)
	}
	if m.NFeatures() != len(s.Features) {
		t.Fatalf("model has %d features, features.json lists %d", m.NFeatures(), len(s.Features))
	}
	b, err := os.ReadFile("testvectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	for i, f := range s.Features {
		if v.FeatureNames[i] != f.Name {
			t.Fatalf("feature %d: testvectors %q != features.json %q", i, v.FeatureNames[i], f.Name)
		}
	}
	if len(v.Rows) < 10 || len(v.Rows) != len(v.Scores) {
		t.Fatalf("bad testvectors: %d rows, %d scores", len(v.Rows), len(v.Scores))
	}
	tol := math.Max(v.Tolerance, 1e-9)
	for i, row := range v.Rows {
		x := make([]float64, len(row))
		for j, p := range row {
			if p == nil {
				x[j] = math.NaN()
			} else {
				x[j] = *p
			}
		}
		got := m.PredictSingle(x, 0)
		if math.Abs(got-v.Scores[i]) > tol*math.Max(1, math.Abs(v.Scores[i])) {
			t.Errorf("row %d: go %.12g, python %.12g", i, got, v.Scores[i])
		}
	}
}
