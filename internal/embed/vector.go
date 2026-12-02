package embed

import (
	"encoding/binary"
	"errors"
	"math"
	"runtime"
	"sort"
	"sync"
)

// Vector blobs in the vectors table:
//
//	int8:    0x01 | float32 LE scale | dim x int8      (value = q * scale)
//	float16: 0x02 | dim x float16 LE
const (
	blobInt8    = 0x01
	blobFloat16 = 0x02
)

// Quantize returns the int8 codes and scale of v (scale = max|v| / 127).
func Quantize(v []float32) ([]int8, float32) {
	var amax float32
	for _, x := range v {
		if a := float32(math.Abs(float64(x))); a > amax {
			amax = a
		}
	}
	q := make([]int8, len(v))
	if amax == 0 {
		return q, 0
	}
	s := amax / 127
	for i, x := range v {
		r := math.RoundToEven(float64(x / s))
		if r > 127 {
			r = 127
		} else if r < -127 {
			r = -127
		}
		q[i] = int8(r)
	}
	return q, s
}

// EncodeInt8 serialises v as an int8 blob.
func EncodeInt8(v []float32) []byte {
	q, s := Quantize(v)
	b := make([]byte, 5+len(q))
	b[0] = blobInt8
	binary.LittleEndian.PutUint32(b[1:], math.Float32bits(s))
	for i, x := range q {
		b[5+i] = byte(x)
	}
	return b
}

// EncodeFloat16 serialises v as a float16 blob.
func EncodeFloat16(v []float32) []byte {
	b := make([]byte, 1+2*len(v))
	b[0] = blobFloat16
	for i, x := range v {
		binary.LittleEndian.PutUint16(b[1+2*i:], f32ToF16(x))
	}
	return b
}

// DecodeVector parses a blob of either format into float32.
func DecodeVector(b []byte) ([]float32, error) {
	if len(b) == 0 {
		return nil, errors.New("empty vector blob")
	}
	switch b[0] {
	case blobInt8:
		if len(b) < 5 {
			return nil, errors.New("short int8 blob")
		}
		s := math.Float32frombits(binary.LittleEndian.Uint32(b[1:]))
		v := make([]float32, len(b)-5)
		for i := range v {
			v[i] = float32(int8(b[5+i])) * s
		}
		return v, nil
	case blobFloat16:
		if (len(b)-1)%2 != 0 {
			return nil, errors.New("odd float16 blob")
		}
		v := make([]float32, (len(b)-1)/2)
		for i := range v {
			v[i] = f16ToF32(binary.LittleEndian.Uint16(b[1+2*i:]))
		}
		return v, nil
	}
	return nil, errors.New("unknown vector blob format")
}

// Index is an in-memory int8 vector index with brute-force cosine top-k.
// Vectors are expected to be L2-normalised (cosine = dot product).
type Index struct {
	Dim    int
	IDs    []string
	data   []int8
	scales []float32
}

// NewIndex returns an empty index of dimension dim.
func NewIndex(dim int) *Index { return &Index{Dim: dim} }

// Len is the number of vectors.
func (ix *Index) Len() int { return len(ix.IDs) }

// Add appends a float vector (quantized on insert).
func (ix *Index) Add(id string, v []float32) error {
	if len(v) != ix.Dim {
		return errors.New("embed: vector dimension mismatch")
	}
	q, s := Quantize(v)
	ix.IDs = append(ix.IDs, id)
	ix.data = append(ix.data, q...)
	ix.scales = append(ix.scales, s)
	return nil
}

// AddBlob appends a stored blob; int8 blobs are copied without requantizing.
func (ix *Index) AddBlob(id string, b []byte) error {
	if len(b) == 5+ix.Dim && b[0] == blobInt8 {
		ix.IDs = append(ix.IDs, id)
		for _, x := range b[5:] {
			ix.data = append(ix.data, int8(x))
		}
		ix.scales = append(ix.scales, math.Float32frombits(binary.LittleEndian.Uint32(b[1:])))
		return nil
	}
	v, err := DecodeVector(b)
	if err != nil {
		return err
	}
	return ix.Add(id, v)
}

// Vector returns the dequantized vector i.
func (ix *Index) Vector(i int) []float32 {
	v := make([]float32, ix.Dim)
	s := ix.scales[i]
	for j, x := range ix.data[i*ix.Dim : (i+1)*ix.Dim] {
		v[j] = float32(x) * s
	}
	return v
}

// Hit is one search result.
type Hit struct {
	Index int
	ID    string
	Score float32 // cosine similarity (approximate, int8)
}

// Search returns the k most similar vectors to q (highest cosine first; ties by
// insertion order). keep, if non-nil, filters candidates by position.
func (ix *Index) Search(q []float32, k int, keep func(i int) bool) []Hit {
	return ix.searchRange(q, k, 0, ix.Len(), keep, 0)
}

// SearchMin is Search restricted to scores >= min.
func (ix *Index) SearchMin(q []float32, k int, min float32, keep func(i int) bool) []Hit {
	return ix.searchRange(q, k, 0, ix.Len(), keep, min)
}

func (ix *Index) searchRange(q []float32, k, lo, hi int, keep func(i int) bool, min float32) []Hit {
	if k <= 0 || len(q) != ix.Dim {
		return nil
	}
	qq, qs := Quantize(q)
	if qs == 0 {
		return nil
	}
	h := topK{k: k}
	d := ix.Dim
	for i := lo; i < hi; i++ {
		if keep != nil && !keep(i) {
			continue
		}
		s := float32(dotInt8(qq, ix.data[i*d:(i+1)*d])) * qs * ix.scales[i]
		if s < min {
			continue
		}
		h.push(i, s)
	}
	out := h.sorted()
	for j := range out {
		out[j].ID = ix.IDs[out[j].Index]
	}
	return out
}

// SearchParallel runs Search for many queries on all CPUs; results are in query order.
func (ix *Index) SearchParallel(qs [][]float32, k int, min float32, keep func(q, i int) bool) [][]Hit {
	out := make([][]Hit, len(qs))
	workers := runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for qi := range next {
				var f func(int) bool
				if keep != nil {
					qi := qi
					f = func(i int) bool { return keep(qi, i) }
				}
				out[qi] = ix.searchRange(qs[qi], k, 0, ix.Len(), f, min)
			}
		}()
	}
	for qi := range qs {
		next <- qi
	}
	close(next)
	wg.Wait()
	return out
}

func dotInt8(a, b []int8) int32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 int32
	i := 0
	for ; i+8 <= len(a); i += 8 {
		s0 += int32(a[i])*int32(b[i]) + int32(a[i+4])*int32(b[i+4])
		s1 += int32(a[i+1])*int32(b[i+1]) + int32(a[i+5])*int32(b[i+5])
		s2 += int32(a[i+2])*int32(b[i+2]) + int32(a[i+6])*int32(b[i+6])
		s3 += int32(a[i+3])*int32(b[i+3]) + int32(a[i+7])*int32(b[i+7])
	}
	for ; i < len(a); i++ {
		s0 += int32(a[i]) * int32(b[i])
	}
	return s0 + s1 + s2 + s3
}

// topK keeps the k best (score desc, index asc) in a min-heap.
type topK struct {
	k int
	h []Hit
}

func worse(a, b Hit) bool { // a ranks below b
	if a.Score != b.Score {
		return a.Score < b.Score
	}
	return a.Index > b.Index
}

func (t *topK) push(i int, s float32) {
	x := Hit{Index: i, Score: s}
	if len(t.h) < t.k {
		t.h = append(t.h, x)
		for c := len(t.h) - 1; c > 0; {
			p := (c - 1) / 2
			if !worse(t.h[c], t.h[p]) {
				break
			}
			t.h[c], t.h[p] = t.h[p], t.h[c]
			c = p
		}
		return
	}
	if !worse(t.h[0], x) {
		return
	}
	t.h[0] = x
	for p := 0; ; {
		l, r, m := 2*p+1, 2*p+2, p
		if l < len(t.h) && worse(t.h[l], t.h[m]) {
			m = l
		}
		if r < len(t.h) && worse(t.h[r], t.h[m]) {
			m = r
		}
		if m == p {
			break
		}
		t.h[p], t.h[m] = t.h[m], t.h[p]
		p = m
	}
}

func (t *topK) sorted() []Hit {
	out := append([]Hit(nil), t.h...)
	sort.Slice(out, func(a, b int) bool { return worse(out[b], out[a]) })
	return out
}

// f16ToF32 converts an IEEE 754 half-precision value.
func f16ToF32(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	man := uint32(h) & 0x3ff
	switch {
	case exp == 0:
		if man == 0 {
			return math.Float32frombits(sign)
		}
		// subnormal
		e := uint32(127 - 15 + 1)
		for man&0x400 == 0 {
			man <<= 1
			e--
		}
		man &= 0x3ff
		return math.Float32frombits(sign | e<<23 | man<<13)
	case exp == 0x1f:
		return math.Float32frombits(sign | 0xff<<23 | man<<13)
	}
	return math.Float32frombits(sign | (exp+127-15)<<23 | man<<13)
}

// f32ToF16 converts to half precision (round to nearest even; overflow -> inf).
func f32ToF16(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16(b>>16) & 0x8000
	exp := int32(b>>23&0xff) - 127 + 15
	man := b & 0x7fffff
	if b&0x7fffffff > 0x7f800000 { // NaN
		return sign | 0x7e00
	}
	if exp >= 0x1f {
		return sign | 0x7c00
	}
	if exp <= 0 {
		if exp < -10 {
			return sign
		}
		man |= 0x800000
		shift := uint32(14 - exp)
		half := uint32(1) << (shift - 1)
		r := man >> shift
		if rem := man & (1<<shift - 1); rem > half || rem == half && r&1 == 1 {
			r++
		}
		return sign | uint16(r)
	}
	r := uint32(exp)<<10 | man>>13
	if rem := man & 0x1fff; rem > 0x1000 || rem == 0x1000 && r&1 == 1 {
		r++
	}
	return sign | uint16(r)
}
