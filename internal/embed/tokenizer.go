package embed

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// TokenizerSpec mirrors the Hugging Face tokenizers pipeline the static models use:
// BertNormalizer + BertPreTokenizer + WordPiece (no post-processor: model2vec encodes
// with add_special_tokens=False).
type TokenizerSpec struct {
	Type                    string       `json:"type"` // WordPiece
	CleanText               bool         `json:"clean_text"`
	HandleChineseChars      bool         `json:"handle_chinese_chars"`
	StripAccents            bool         `json:"strip_accents"`
	Lowercase               bool         `json:"lowercase"`
	UnkToken                string       `json:"unk_token"`
	ContinuingSubwordPrefix string       `json:"continuing_subword_prefix"`
	MaxInputCharsPerWord    int          `json:"max_input_chars_per_word"`
	AddedTokens             []AddedToken `json:"added_tokens"`
}

// AddedToken is a special token matched literally in the raw input before normalization.
type AddedToken struct {
	ID         int    `json:"id"`
	Content    string `json:"content"`
	Normalized bool   `json:"normalized"`
}

// WordPiece is a BERT-style tokenizer over a fixed vocabulary.
type WordPiece struct {
	spec  TokenizerSpec
	vocab map[string]int32
	unk   int32
	added []AddedToken // longest first
}

// NewWordPiece builds a tokenizer; tokens are indexed by id.
func NewWordPiece(spec TokenizerSpec, tokens []string) *WordPiece {
	w := &WordPiece{spec: spec, vocab: make(map[string]int32, len(tokens)), unk: -1}
	for i, t := range tokens {
		if _, dup := w.vocab[t]; !dup {
			w.vocab[t] = int32(i)
		}
	}
	if id, ok := w.vocab[spec.UnkToken]; ok {
		w.unk = id
	}
	if w.spec.MaxInputCharsPerWord <= 0 {
		w.spec.MaxInputCharsPerWord = 100
	}
	for _, a := range spec.AddedTokens {
		if a.Content != "" && !a.Normalized {
			w.added = append(w.added, a)
		}
	}
	// longest match first (the HF matcher is leftmost-longest)
	for i := 1; i < len(w.added); i++ {
		for j := i; j > 0 && len(w.added[j].Content) > len(w.added[j-1].Content); j-- {
			w.added[j], w.added[j-1] = w.added[j-1], w.added[j]
		}
	}
	return w
}

// Unk returns the id of the unknown token (-1 if the vocabulary has none).
func (w *WordPiece) Unk() int32 { return w.unk }

// Encode returns the token ids of text (no special tokens added).
func (w *WordPiece) Encode(text string) []int32 {
	var ids []int32
	for len(text) > 0 {
		pos, tok := w.nextAdded(text)
		if pos < 0 {
			ids = w.encodePlain(text, ids)
			break
		}
		ids = w.encodePlain(text[:pos], ids)
		ids = append(ids, int32(tok.ID))
		text = text[pos+len(tok.Content):]
	}
	return ids
}

func (w *WordPiece) nextAdded(text string) (int, AddedToken) {
	best, bestTok := -1, AddedToken{}
	for _, a := range w.added {
		if p := strings.Index(text, a.Content); p >= 0 && (best < 0 || p < best) {
			best, bestTok = p, a
		}
	}
	return best, bestTok
}

func (w *WordPiece) encodePlain(text string, ids []int32) []int32 {
	if text == "" {
		return ids
	}
	for _, word := range preTokenize(w.normalize(text)) {
		ids = w.wordPiece(word, ids)
	}
	return ids
}

// normalize implements BertNormalizer: clean text, pad CJK ideographs with spaces,
// strip accents (NFD, drop Mn), lowercase.
func (w *WordPiece) normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if w.spec.CleanText {
			if r == 0 || r == 0xFFFD || isControl(r) {
				continue
			}
			if isWhitespace(r) {
				r = ' '
			}
		}
		if w.spec.HandleChineseChars && isChinese(r) {
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if w.spec.StripAccents {
		out = norm.NFD.String(out)
		b.Reset()
		for _, r := range out {
			if !unicode.Is(unicode.Mn, r) {
				b.WriteRune(r)
			}
		}
		out = b.String()
	}
	if w.spec.Lowercase {
		out = lowerFull(out)
	}
	return out
}

// lowerFull lowercases like Rust's char::to_lowercase (full Unicode mapping): the only
// multi-rune lowercase mapping in Unicode is U+0130 -> "i̇".
func lowerFull(s string) string {
	if !strings.ContainsRune(s, 'İ') {
		return strings.Map(unicode.ToLower, s)
	}
	var b strings.Builder
	for _, r := range s {
		if r == 'İ' {
			b.WriteString("i̇")
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// preTokenize implements BertPreTokenizer: split on whitespace, isolate punctuation.
func preTokenize(s string) []string {
	var out []string
	start := -1
	for i, r := range s {
		switch {
		case unicode.IsSpace(r):
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		case isBertPunct(r):
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
			out = append(out, s[i:i+utf8.RuneLen(r)])
		default:
			if start < 0 {
				start = i
			}
		}
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

func (w *WordPiece) wordPiece(word string, ids []int32) []int32 {
	if utf8.RuneCountInString(word) > w.spec.MaxInputCharsPerWord {
		if w.unk >= 0 {
			ids = append(ids, w.unk)
		}
		return ids
	}
	mark := len(ids)
	start := 0
	for start < len(word) {
		end := len(word)
		found := int32(-1)
		for end > start {
			sub := word[start:end]
			if start > 0 {
				sub = w.spec.ContinuingSubwordPrefix + sub
			}
			if id, ok := w.vocab[sub]; ok {
				found = id
				break
			}
			_, size := utf8.DecodeLastRuneInString(word[start:end])
			end -= size
		}
		if found < 0 {
			ids = ids[:mark]
			if w.unk >= 0 {
				ids = append(ids, w.unk)
			}
			return ids
		}
		ids = append(ids, found)
		start = end
	}
	return ids
}

// isWhitespace: \t \n \r and Unicode White_Space.
func isWhitespace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\r' || unicode.IsSpace(r) || unicode.Is(unicode.White_Space, r)
}

// isControl: Unicode "Other" (Cc, Cf, Co, Cs, Cn) except \t \n \r.
func isControl(r rune) bool {
	if r == '\t' || r == '\n' || r == '\r' {
		return false
	}
	if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs) {
		return true
	}
	// Cn: unassigned code points
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.C)
}

func isBertPunct(r rune) bool {
	if r < 128 {
		return (r >= 33 && r <= 47) || (r >= 58 && r <= 64) || (r >= 91 && r <= 96) || (r >= 123 && r <= 126)
	}
	return unicode.IsPunct(r)
}

func isChinese(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) || (r >= 0x20000 && r <= 0x2A6DF) ||
		(r >= 0x2A700 && r <= 0x2B73F) || (r >= 0x2B740 && r <= 0x2B81F) || (r >= 0x2B920 && r <= 0x2CEAF) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0x2F800 && r <= 0x2FA1F)
}
