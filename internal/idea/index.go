package idea

import (
	"context"
	"database/sql"
	"strings"
	"unicode"

	"github.com/tobiasbarthold/lacuna/internal/embed"
)

// Encoder embeds query text (an *embed.Model).
type Encoder interface {
	Encode(text string) []float32
}

// Index is the embedding side of idea search over an in-memory problem vector index.
// It implements ProblemSearcher and Similarity.
type Index struct {
	Enc Encoder
	Ix  *embed.Index
	pos map[string]int
}

// NewIndex wraps a problem vector index (ids = problem ids).
func NewIndex(enc Encoder, ix *embed.Index) *Index {
	pos := make(map[string]int, ix.Len())
	for i, id := range ix.IDs {
		pos[id] = i
	}
	return &Index{Enc: enc, Ix: ix, pos: pos}
}

// Problems implements ProblemSearcher.
func (x *Index) Problems(text string, k int) []embed.Hit {
	return x.Ix.Search(x.Enc.Encode(text), k, nil)
}

// Similarity implements Similarity.
func (x *Index) Similarity(text string, ids []string) []float32 {
	out := make([]float32, len(ids))
	q := x.Enc.Encode(text)
	for i, id := range ids {
		p, ok := x.pos[id]
		if !ok {
			continue
		}
		v := x.Ix.Vector(p)
		var dot float32
		for j := range q {
			dot += q[j] * v[j]
		}
		out[i] = dot
	}
	return out
}

// FTS is the lexical side of idea search: an OR query over the significant words of the
// query against problems_fts (porter-stemmed titles and statements), ranked by BM25 with
// titles weighted 3:1. Unlike the search box (all words must match), an idea rarely shares
// every word with a problem, so any significant word may match and BM25 favours the rare ones.
type FTS struct {
	DB *sql.DB
}

// ProblemIDs implements Lexical.
func (f FTS) ProblemIDs(ctx context.Context, query string, k int) ([]string, error) {
	match := ORQuery(query)
	if match == "" {
		return nil, nil
	}
	rows, err := f.DB.QueryContext(ctx, `SELECT p.id FROM problems_fts f JOIN problems p ON p.rowid = f.rowid
		WHERE problems_fts MATCH ? ORDER BY bm25(problems_fts, 3.0, 1.0) LIMIT ?`, match, k)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ORQuery turns free text into an FTS5 query of quoted significant words joined by OR
// (stop words, single letters and pure punctuation dropped). Empty when nothing is left.
func ORQuery(text string) string {
	var parts []string
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '\'')
	}) {
		tok = strings.Trim(tok, "-'")
		if len([]rune(tok)) < 2 || stopWords[tok] || seen[tok] {
			continue
		}
		seen[tok] = true
		parts = append(parts, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
		if len(parts) == 12 {
			break
		}
	}
	return strings.Join(parts, " OR ")
}

var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an the and or of to in on for with without by from at as is are was were be been being
		it its this that these those there their they them we our you your he she his her i me my not no nor but if then than
		so such can could would should will shall may might must do does did done how what why when where which who whom whose
		whether into onto over under up down out about above below between through during before after again further once
		all any both each few more most other some own same very just also only too much many really make making made get
		getting way ways thing things one ones two use using used new old good best better quickly easy easily whole every
		instead same up idea ideas problem problems question questions`) {
		m[w] = true
	}
	return m
}()
