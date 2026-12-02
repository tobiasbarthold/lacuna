package embed

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

type parityFile struct {
	Model   string    `json:"model"`
	Texts   []string  `json:"texts"`
	TokenID [][]int32 `json:"token_ids_first60"`
	Dim     int       `json:"dim"`
	Vectors string    `json:"vectors_f16_b64"`
}

// findModelFile looks for model-<name> in $LACUNA_EMBED_MODEL_DIR, the repo's
// pipeline/embed/models (written by export_model.py) and the default data dir.
func findModelFile(t *testing.T, name string) string {
	t.Helper()
	var dirs []string
	if d := os.Getenv("LACUNA_EMBED_MODEL_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	dirs = append(dirs, filepath.Join("..", "..", "pipeline", "embed", "models"))
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, ".lacuna", "models"))
	}
	for _, d := range dirs {
		p := filepath.Join(d, "model-"+name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Skipf("model-%s not found (set LACUNA_EMBED_MODEL_DIR or run scripts/publish-model.sh)", name)
	return ""
}

// TestParity compares Go vectors (int8 weights) with the Python model2vec reference
// (float32 weights) on 100 strings: cosine >= 0.999 each, and token ids match exactly.
func TestParity(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "parity_"+DefaultModel+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var pf parityFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		t.Fatal(err)
	}
	m, err := Load(findModelFile(t, pf.Model))
	if err != nil {
		t.Fatal(err)
	}
	vb, _ := base64.StdEncoding.DecodeString(pf.Vectors)
	if len(vb) != len(pf.Texts)*pf.Dim*2 || len(pf.Texts) != 100 {
		t.Fatalf("parity file: %d bytes for %d texts", len(vb), len(pf.Texts))
	}
	for i, ids := range pf.TokenID {
		got := m.Tokenize(pf.Texts[i])
		if !equalIDs(got, ids) {
			t.Errorf("text %d %.40q: token ids differ:\n go %v\n py %v", i, pf.Texts[i], head(got), head(ids))
		}
	}
	minCos := 2.0
	for i, text := range pf.Texts {
		want := make([]float32, pf.Dim)
		for j := range want {
			want[j] = f16ToF32(binary.LittleEndian.Uint16(vb[(i*pf.Dim+j)*2:]))
		}
		got := m.Encode(text)
		c := cosine(got, want)
		if vnorm(want) == 0 && vnorm(got) == 0 {
			c = 1
		}
		if c < minCos {
			minCos = c
		}
		if c < 0.999 {
			t.Errorf("text %d %.40q: cosine %.5f < 0.999", i, text, c)
		}
	}
	t.Logf("min cosine over %d texts: %.6f", len(pf.Texts), minCos)
}

func head(x []int32) []int32 {
	if len(x) > 20 {
		return x[:20]
	}
	return x
}

func equalIDs(a, b []int32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func vnorm(a []float32) float64 {
	var s float64
	for _, v := range a {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s)
}

func cosine(a, b []float32) float64 {
	var d float64
	for i := range a {
		d += float64(a[i]) * float64(b[i])
	}
	na, nb := vnorm(a), vnorm(b)
	if na == 0 || nb == 0 {
		return 0
	}
	return d / (na * nb)
}

// BenchmarkEncode embeds a typical abstract-length text (needs the local model file).
func BenchmarkEncode(b *testing.B) {
	p := filepath.Join("..", "..", "pipeline", "embed", "models", "model-"+DefaultModel)
	m, err := Load(p)
	if err != nil {
		b.Skip("model file not built locally")
	}
	text := "Positive-energy warp drive spacetimes. We construct Alcubierre-type warp drive metrics satisfying the weak energy condition. " +
		"Using a new family of shift vectors we show that the required negative energy density can be avoided for subluminal bubbles, " +
		"and we estimate the total energy budget in terms of the bubble radius and wall thickness. Implications for horizon formation, " +
		"quantum inequalities and the stability of the solutions are discussed, together with numerical evolutions in 3+1 dimensions."
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Encode(text)
	}
}
