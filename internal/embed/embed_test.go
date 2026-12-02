package embed

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

var toySpec = TokenizerSpec{
	Type: "WordPiece", CleanText: true, HandleChineseChars: true, StripAccents: true, Lowercase: true,
	UnkToken: "[UNK]", ContinuingSubwordPrefix: "##", MaxInputCharsPerWord: 10,
	AddedTokens: []AddedToken{{ID: 1, Content: "[UNK]"}, {ID: 2, Content: "[CLS]"}},
}

var toyVocab = []string{"[PAD]", "[UNK]", "[CLS]", "warp", "drive", "erdos", "##s", "un", "##solved", "!", "東", "$", "cafe", "∑x"}

func TestWordPiece(t *testing.T) {
	w := NewWordPiece(toySpec, toyVocab)
	cases := []struct {
		in   string
		want []int32
	}{
		{"Warp DRIVE!", []int32{3, 4, 9}},
		{"Erdős", []int32{5}},            // accent stripped, lowercased
		{"Erdőss", []int32{5, 6}},        // greedy longest match + continuation
		{"unsolved", []int32{7, 8}},      // subwords
		{"unknownword", []int32{1}},      // > max chars per word -> [UNK]
		{"warpx", []int32{1}},            // unmatched tail -> whole word [UNK]
		{"東京", []int32{10, 1}},           // CJK chars split individually
		{"$cafe", []int32{11, 12}},       // ASCII symbol is BERT punctuation
		{"∑x", []int32{13}},              // non-ASCII symbol is not split
		{"warp​drive", []int32{1}},       // zero-width space (Cf) removed -> "warpdrive"
		{"warp drive", []int32{3, 4}},    // NBSP is whitespace
		{"x[CLS]warp", []int32{1, 2, 3}}, // added token matched on raw text
		{"Café", []int32{12}},
		{"", nil},
	}
	for _, c := range cases {
		if got := w.Encode(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Encode(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

// toyModel writes a model file in the export_model.py layout.
func toyModel(t testing.TB, emb [][]float32, weights []float32) *Model {
	t.Helper()
	h := Header{Format: 1, Name: "toy", Dim: len(emb[0]), Rows: len(emb), VocabSize: len(toyVocab), Quant: "int8",
		Normalize: true, MedianTokenLength: 4, MaxLength: 3, UnkID: 1, HasWeights: weights != nil, Tokenizer: toySpec}
	var buf bytes.Buffer
	buf.WriteString(fileMagic)
	hj, _ := json.Marshal(h)
	binary.Write(&buf, binary.LittleEndian, uint32(len(hj)))
	buf.Write(hj)
	for _, s := range toyVocab {
		binary.Write(&buf, binary.LittleEndian, uint16(len(s)))
		buf.WriteString(s)
	}
	if weights != nil {
		binary.Write(&buf, binary.LittleEndian, weights)
	}
	var qs [][]int8
	for _, row := range emb {
		q, s := Quantize(row)
		binary.Write(&buf, binary.LittleEndian, s)
		qs = append(qs, q)
	}
	for _, q := range qs {
		binary.Write(&buf, binary.LittleEndian, q)
	}
	m, err := Read(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEncodePooling(t *testing.T) {
	emb := make([][]float32, len(toyVocab))
	for i := range emb {
		emb[i] = []float32{0, 0, 0}
	}
	emb[3] = []float32{1, 0, 0} // warp
	emb[4] = []float32{0, 1, 0} // drive
	emb[5] = []float32{0, 0, 1} // erdos
	m := toyModel(t, emb, nil)
	v := m.Encode("warp drive zzz") // zzz -> [UNK], dropped
	s := float32(1 / math.Sqrt2)
	if math.Abs(float64(v[0]-s)) > 1e-6 || math.Abs(float64(v[1]-s)) > 1e-6 || v[2] != 0 {
		t.Fatalf("mean pooling + L2: got %v", v)
	}
	// MaxLength 3 tokens: the fourth token is cut.
	if ids := m.Tokenize("warp!!!!"); len(ids) != 3 {
		t.Fatalf("max length: %v", ids)
	}
	// MaxLength*MedianTokenLength = 12 characters are kept before tokenizing.
	if ids := m.Tokenize("warp drive  erdos"); !reflect.DeepEqual(ids, []int32{3, 4}) {
		t.Fatalf("char truncation: %v", ids)
	}
	if v := m.Encode("zzz"); vnorm(v) != 0 {
		t.Fatalf("unknown-only text must give zero vector, got %v", v)
	}
	// weights scale tokens before the mean
	w := make([]float32, len(toyVocab))
	w[3], w[4] = 3, 1
	m2 := toyModel(t, emb, w)
	v = m2.Encode("warp drive")
	if math.Abs(float64(v[0]/v[1])-3) > 1e-5 {
		t.Fatalf("weighted pooling: %v", v)
	}
}

func TestBlobs(t *testing.T) {
	v := []float32{0.5, -0.25, 0.125, 0, 1e-5, -0.9}
	for _, enc := range []func([]float32) []byte{EncodeInt8, EncodeFloat16} {
		got, err := DecodeVector(enc(v))
		if err != nil {
			t.Fatal(err)
		}
		for i := range v {
			if math.Abs(float64(got[i]-v[i])) > 0.004 {
				t.Fatalf("roundtrip %d: %v vs %v", i, got, v)
			}
		}
	}
	for _, f := range []float32{0, 1, -2.5, 65504, 6.1e-5, 1e-7, 3.14159} {
		if g := f16ToF32(f32ToF16(f)); math.Abs(float64(g-f)) > math.Abs(float64(f))*1e-3+1e-7 {
			t.Errorf("f16(%g) = %g", f, g)
		}
	}
	if _, err := DecodeVector([]byte{9, 1}); err == nil {
		t.Error("unknown format must fail")
	}
}

func randUnit(r *rand.Rand, d int) []float32 {
	v := make([]float32, d)
	var n float64
	for i := range v {
		v[i] = float32(r.NormFloat64())
		n += float64(v[i] * v[i])
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(n))
	}
	return v
}

func TestIndexTopK(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	ix := NewIndex(32)
	var vs [][]float32
	for i := 0; i < 500; i++ {
		v := randUnit(r, 32)
		vs = append(vs, v)
		ix.Add(string(rune('a'+i%26))+string(rune(i)), v)
	}
	q := vs[42]
	hits := ix.Search(q, 5, nil)
	if len(hits) != 5 || hits[0].Index != 42 || hits[0].Score < 0.99 {
		t.Fatalf("self must rank first: %+v", hits)
	}
	// exact float ranking agrees with int8 ranking on the top hits (well separated here)
	type sc struct {
		i int
		s float64
	}
	var exact []sc
	for i, v := range vs {
		exact = append(exact, sc{i, float64(dotF(q, v))})
	}
	for a := 0; a < len(exact); a++ {
		for b := a + 1; b < len(exact); b++ {
			if exact[b].s > exact[a].s {
				exact[a], exact[b] = exact[b], exact[a]
			}
		}
	}
	for j := 0; j < 2; j++ {
		if hits[j].Index != exact[j].i {
			t.Errorf("rank %d: int8 %d vs exact %d", j, hits[j].Index, exact[j].i)
		}
	}
	for j := 1; j < len(hits); j++ {
		if hits[j].Score > hits[j-1].Score {
			t.Fatal("hits not sorted")
		}
	}
	// filter + threshold
	hits = ix.SearchMin(q, 10, 0.5, func(i int) bool { return i != 42 })
	for _, h := range hits {
		if h.Index == 42 || h.Score < 0.5 {
			t.Fatalf("filter/min violated: %+v", h)
		}
	}
	// ties: equal vectors rank by insertion order
	tx := NewIndex(2)
	tx.Add("x", []float32{1, 0})
	tx.Add("y", []float32{1, 0})
	tx.Add("z", []float32{0, 1})
	if h := tx.Search([]float32{1, 0}, 2, nil); h[0].ID != "x" || h[1].ID != "y" {
		t.Fatalf("tie order: %+v", h)
	}
	// parallel == serial
	par := ix.SearchParallel([][]float32{vs[1], vs[2]}, 3, -1, nil)
	if !reflect.DeepEqual(par[1], ix.Search(vs[2], 3, nil)) {
		t.Fatal("parallel search differs")
	}
	// blob path
	bx := NewIndex(32)
	bx.AddBlob("p", EncodeInt8(vs[7]))
	bx.AddBlob("q", EncodeFloat16(vs[8]))
	if h := bx.Search(vs[8], 1, nil); h[0].ID != "q" {
		t.Fatalf("blob index: %+v", h)
	}
}

func dotF(a, b []float32) float32 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

// TestSearchLatency measures one-core brute-force top-k on 170k x 256 vectors
// (~70k problems + ~100k items); the target is < 50 ms per query.
func TestSearchLatency(t *testing.T) {
	if testing.Short() || raceEnabled {
		t.Skip("timing test: skipped with -short / -race")
	}
	r := rand.New(rand.NewSource(2))
	ix := NewIndex(256)
	base := randUnit(r, 256)
	for i := 0; i < 170000; i++ {
		if i%1000 == 0 {
			base = randUnit(r, 256)
		}
		ix.Add("", base)
	}
	q := randUnit(r, 256)
	ix.Search(q, 20, nil)
	const n = 10
	start := time.Now()
	for i := 0; i < n; i++ {
		ix.Search(q, 20, nil)
	}
	per := time.Since(start) / n
	t.Logf("brute-force top-20 over %d x %d int8: %v per query (one core)", ix.Len(), ix.Dim, per)
	if per > 200*time.Millisecond { // generous bound for slow/race CI; docs report the real figure
		t.Errorf("search too slow: %v", per)
	}
}
