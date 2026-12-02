package feed

import (
	"html"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

var (
	reTags       = regexp.MustCompile(`(?s)<(script|style)[^>]*>.*?</(script|style)>|<[^>]*>`)
	reSpace      = regexp.MustCompile(`\s+`)
	reTitleNoise = regexp.MustCompile(`(?i)^(show hn|ask hn|tell hn|launch hn)\s*:\s*|\s*[\[(](pdf|video|paper|preprint|\d{4})[\])]\s*$`)
)

// StripHTML removes tags, unescapes entities and collapses whitespace.
func StripHTML(s string) string {
	s = reTags.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
}

// CleanText collapses whitespace and unescapes HTML entities.
func CleanText(s string) string {
	return strings.TrimSpace(reSpace.ReplaceAllString(html.UnescapeString(s), " "))
}

// Truncate shortens s to at most n runes on a word boundary, adding "…".
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndexByte(cut, ' '); i > n/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.") + "…"
}

// NormalizeTitle lower-cases, strips accents, HN prefixes ("Show HN:") and
// suffixes ("[pdf]", "(2024)"), replaces punctuation with spaces and collapses whitespace.
func NormalizeTitle(t string) string {
	t = CleanText(t)
	for {
		n := reTitleNoise.ReplaceAllString(t, "")
		if n == t {
			break
		}
		t = n
	}
	t = norm.NFKD.String(strings.ToLower(t))
	var b strings.Builder
	for _, r := range t {
		switch {
		case unicode.Is(unicode.Mn, r):
			// drop combining marks (accents)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// TitleShingles returns the set of character 3-grams of the normalized title
// (spaces kept, so word boundaries count).
func TitleShingles(norm string) map[string]struct{} {
	out := map[string]struct{}{}
	r := []rune(" " + norm + " ")
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])] = struct{}{}
	}
	return out
}

// Jaccard similarity of two shingle sets.
func Jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// TitleSimilarity returns the Jaccard similarity of two raw titles' shingles.
func TitleSimilarity(a, b string) float64 {
	return Jaccard(TitleShingles(NormalizeTitle(a)), TitleShingles(NormalizeTitle(b)))
}

// TitleSimThreshold is the minimum shingle Jaccard for two titles to be the same work.
const TitleSimThreshold = 0.8

// MinTitleLen is the minimum normalized title length (runes) for title-based merging;
// short titles ("Introduction", "Qwen3") are too ambiguous.
const MinTitleLen = 24

// words splits normalized text into tokens.
func words(s string) []string { return strings.Fields(s) }
