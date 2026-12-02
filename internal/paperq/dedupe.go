package paperq

import (
	"strings"
	"unicode"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// DupThreshold is the word-set Jaccard similarity above which two questions are duplicates.
const DupThreshold = 0.6

var stop = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an the and or of to in on for with without by from at as is are was were be been can could
		would should will how what why when where which who whether does do did it its this that these those there their they we our
		not no than then into over under such more most other some any all each between about under remain remains still open
		question questions problem problems`) {
		m[w] = true
	}
	return m
}()

func wordsOf(s string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) < 2 || stop[w] {
			continue
		}
		if len(w) > 4 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			w = w[:len(w)-1]
		}
		out = append(out, w)
	}
	return out
}

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range wordsOf(s) {
		m[w] = true
	}
	return m
}

// Jaccard is the word-set similarity of a and b.
func Jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for w := range a {
		if b[w] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// Dedupe drops questions that duplicate an earlier question of the batch or an existing
// catalog problem text, and renumbers each paper's questions q1..qn. Existing texts are
// indexed by word so the check stays fast against the full catalog.
func Dedupe(recs []model.Problem, existing []string) []model.Problem {
	byWord := map[string][]int{}
	var sets []map[string]bool
	add := func(text string) {
		s := wordSet(text)
		for w := range s {
			byWord[w] = append(byWord[w], len(sets))
		}
		sets = append(sets, s)
	}
	for _, e := range existing {
		add(e)
	}
	dup := func(s map[string]bool) bool {
		seen := map[int]bool{}
		for w := range s {
			ids := byWord[w]
			if len(ids) > 5000 { // too common to discriminate
				continue
			}
			for _, i := range ids {
				if seen[i] {
					continue
				}
				seen[i] = true
				if Jaccard(s, sets[i]) >= DupThreshold {
					return true
				}
			}
		}
		return false
	}
	var out []model.Problem
	n := map[string]int{}
	for _, p := range recs {
		s := wordSet(p.Statement)
		if len(s) == 0 || dup(s) {
			continue
		}
		add(p.Statement)
		paper := p.ID
		if i := strings.LastIndex(paper, "#q"); i >= 0 {
			paper = paper[:i]
		}
		n[paper]++
		p.ID = paper + "#q" + itoa(n[paper])
		out = append(out, p)
	}
	return out
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}
