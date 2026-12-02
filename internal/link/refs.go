package link

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Exact references in text: arXiv ids, DOIs, Erdős problem numbers, MathOverflow questions.

var (
	reArxiv = regexp.MustCompile(`(?i)(?:arxiv\.org/(?:abs|pdf)/|arxiv:\s*|10\.48550/arxiv\.)((?:[a-z\-]+(?:\.[a-z]{2})?/\d{7})|\d{4}\.\d{4,5})`)
	reDOI   = regexp.MustCompile(`(?i)(?:doi\.org/|doi:\s*|\b)(10\.\d{4,9}/[^\s"'<>(){}\[\],;]+)`)
	reErdos = regexp.MustCompile(`(?i)(?:erd[oőö]s|erdos)[\s-]*(?:problem|conjecture|question)s?\s*(?:no\.?\s*|number\s*|#\s*)?(\d{1,4})\b|erdosproblems\.com/(\d{1,4})\b`)
	reMO    = regexp.MustCompile(`(?i)mathoverflow\.net/(?:questions|q)/(\d+)`)
)

// ArxivIDs returns the distinct arXiv ids (lowercase, no version) mentioned in s.
func ArxivIDs(s string) []string {
	var out []string
	for _, m := range reArxiv.FindAllStringSubmatch(s, -1) {
		out = append(out, strings.ToLower(m[1]))
	}
	return uniq(out)
}

// DOIs returns the distinct DOIs (lowercase) mentioned in s, excluding arXiv DataCite DOIs.
func DOIs(s string) []string {
	var out []string
	for _, m := range reDOI.FindAllStringSubmatch(s, -1) {
		d := strings.ToLower(strings.TrimRight(m[1], ".:"))
		if strings.HasPrefix(d, "10.48550/arxiv.") {
			continue
		}
		out = append(out, d)
	}
	return uniq(out)
}

// ErdosNumbers returns Erdős problem numbers named in s ("Erdős problem #123",
// "Erdős Problem 123", "erdosproblems.com/123").
func ErdosNumbers(s string) []int {
	var out []int
	seen := map[int]bool{}
	for _, m := range reErdos.FindAllStringSubmatch(s, -1) {
		v := m[1]
		if v == "" {
			v = m[2]
		}
		n, err := strconv.Atoi(v)
		if err == nil && n > 0 && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// MathOverflowIDs returns MathOverflow question ids linked in s.
func MathOverflowIDs(s string) []string {
	var out []string
	for _, m := range reMO.FindAllStringSubmatch(s, -1) {
		out = append(out, m[1])
	}
	return uniq(out)
}

func uniq(xs []string) []string {
	if len(xs) == 0 {
		return nil
	}
	sort.Strings(xs)
	out := xs[:1]
	for _, x := range xs[1:] {
		if x != out[len(out)-1] {
			out = append(out, x)
		}
	}
	return out
}
