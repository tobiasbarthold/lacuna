// Package embed is Lacuna's pure-Go (CGO-free) text encoder and vector index.
//
// Models are static (model2vec-style): a per-token embedding table, mean pooling and
// L2 normalisation, so query text typed in the app lands in the same vector space as the
// stored document vectors without a transformer. Weights live in a quantized file
// (int8 + per-row scale; see pipeline/embed/export_model.py for the layout) under
// <data dir>/models, downloaded on first use from a GitHub release asset (see download.go).
package embed

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"unicode/utf8"
)

const fileMagic = "LCNEMB01"

// Header describes a model file.
type Header struct {
	Format            int           `json:"format"`
	Name              string        `json:"name"`
	Source            string        `json:"source"`
	License           string        `json:"license"`
	Dim               int           `json:"dim"`
	Rows              int           `json:"rows"`
	VocabSize         int           `json:"vocab_size"`
	Quant             string        `json:"quant"`
	Normalize         bool          `json:"normalize"`
	MedianTokenLength int           `json:"median_token_length"`
	MaxLength         int           `json:"max_length"`
	UnkID             int           `json:"unk_id"`
	HasWeights        bool          `json:"has_weights"`
	HasMapping        bool          `json:"has_mapping"`
	Tokenizer         TokenizerSpec `json:"tokenizer"`
}

// Model is a loaded static embedding model. It is safe for concurrent use.
type Model struct {
	Header
	tok     *WordPiece
	data    []int8    // Rows x Dim
	scales  []float32 // per row
	weights []float32 // per token id (optional)
	mapping []int32   // token id -> row (optional)
}

// Load reads a model file.
func Load(path string) (*Model, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m, err := Read(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("embed: %s: %w", path, err)
	}
	return m, nil
}

// Read parses a model from r.
func Read(r io.Reader) (*Model, error) {
	magic := make([]byte, len(fileMagic))
	if _, err := io.ReadFull(r, magic); err != nil {
		return nil, err
	}
	if string(magic) != fileMagic {
		return nil, errors.New("not a lacuna embedding model (bad magic)")
	}
	var hl uint32
	if err := binary.Read(r, binary.LittleEndian, &hl); err != nil {
		return nil, err
	}
	if hl > 1<<24 {
		return nil, errors.New("header too large")
	}
	hb := make([]byte, hl)
	if _, err := io.ReadFull(r, hb); err != nil {
		return nil, err
	}
	m := &Model{}
	if err := json.Unmarshal(hb, &m.Header); err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	h := m.Header
	if h.Format != 1 || h.Quant != "int8" || h.Dim <= 0 || h.Rows <= 0 || h.VocabSize <= 0 || h.Tokenizer.Type != "WordPiece" {
		return nil, fmt.Errorf("unsupported model file (format %d, quant %q, tokenizer %q)", h.Format, h.Quant, h.Tokenizer.Type)
	}
	if !h.HasMapping && h.Rows != h.VocabSize {
		return nil, fmt.Errorf("rows %d != vocab %d", h.Rows, h.VocabSize)
	}
	tokens := make([]string, h.VocabSize)
	var lb [2]byte
	buf := make([]byte, 0, 256)
	for i := range tokens {
		if _, err := io.ReadFull(r, lb[:]); err != nil {
			return nil, err
		}
		n := int(binary.LittleEndian.Uint16(lb[:]))
		buf = buf[:n]
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		tokens[i] = string(buf)
	}
	if h.HasMapping {
		m.mapping = make([]int32, h.VocabSize)
		if err := binary.Read(r, binary.LittleEndian, m.mapping); err != nil {
			return nil, err
		}
		for _, v := range m.mapping {
			if v < 0 || int(v) >= h.Rows {
				return nil, errors.New("mapping out of range")
			}
		}
	}
	if h.HasWeights {
		m.weights = make([]float32, h.VocabSize)
		if err := binary.Read(r, binary.LittleEndian, m.weights); err != nil {
			return nil, err
		}
	}
	m.scales = make([]float32, h.Rows)
	if err := binary.Read(r, binary.LittleEndian, m.scales); err != nil {
		return nil, err
	}
	raw := make([]byte, h.Rows*h.Dim)
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, err
	}
	m.data = make([]int8, len(raw))
	for i, b := range raw {
		m.data[i] = int8(b)
	}
	m.tok = NewWordPiece(h.Tokenizer, tokens)
	if m.MaxLength <= 0 {
		m.MaxLength = 512
	}
	return m, nil
}

// Tokenize returns the token ids model2vec pools for text: the text is cut to
// MaxLength*MedianTokenLength characters, unknown tokens are dropped and the result
// is cut to MaxLength tokens.
func (m *Model) Tokenize(text string) []int32 {
	if limit := m.MaxLength * m.MedianTokenLength; limit > 0 && utf8.RuneCountInString(text) > limit {
		n := 0
		for i := range text {
			if n == limit {
				text = text[:i]
				break
			}
			n++
		}
	}
	ids := m.tok.Encode(text)
	if unk := m.tok.Unk(); unk >= 0 {
		k := 0
		for _, id := range ids {
			if id != unk {
				ids[k] = id
				k++
			}
		}
		ids = ids[:k]
	}
	if len(ids) > m.MaxLength {
		ids = ids[:m.MaxLength]
	}
	return ids
}

// Encode embeds text: mean of the (optionally weighted) token vectors, L2-normalised
// when the model says so. Text without known tokens yields the zero vector.
func (m *Model) Encode(text string) []float32 {
	out := make([]float32, m.Dim)
	ids := m.Tokenize(text)
	if len(ids) == 0 {
		return out
	}
	acc := make([]float64, m.Dim)
	for _, id := range ids {
		row := int(id)
		if m.mapping != nil {
			row = int(m.mapping[id])
		}
		s := float64(m.scales[row])
		if m.weights != nil {
			s *= float64(m.weights[id])
		}
		q := m.data[row*m.Dim : (row+1)*m.Dim]
		for j, v := range q {
			acc[j] += s * float64(v)
		}
	}
	inv := 1 / float64(len(ids))
	var norm float64
	for j := range acc {
		acc[j] *= inv
		norm += acc[j] * acc[j]
	}
	scale := 1.0
	if m.Normalize {
		scale = 1 / (math.Sqrt(norm) + 1e-32)
	}
	for j := range acc {
		out[j] = float32(acc[j] * scale)
	}
	return out
}
