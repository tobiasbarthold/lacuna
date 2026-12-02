package catalog

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Source priorities per merged attribute (lower index wins).
var (
	// canonical id: Erdős numbers are the human id of Erdős problems, then Lean names …
	idOrder = []string{"erdosproblems", "formal-conjectures", "wikipedia", "lefttosolve", "openproblemgarden", PaperQuestionsName}
	// title: Wikipedia and lefttosolve carry the common names
	titleOrder = []string{"wikipedia", "lefttosolve", "formal-conjectures", "erdosproblems", "openproblemgarden", PaperQuestionsName}
	// statement (and with it license/attribution): full Apache-2.0 Lean docstrings first
	statementOrder = []string{"formal-conjectures", "lefttosolve", "wikipedia", PaperQuestionsName, "erdosproblems", "openproblemgarden"}
	// status: the curated Erdős database is the most current for its problems
	statusOrder = []string{"erdosproblems", "formal-conjectures", "lefttosolve", "wikipedia", "openproblemgarden", PaperQuestionsName}
)

func rank(order []string, source string) int {
	for i, s := range order {
		if s == source {
			return i
		}
	}
	return len(order)
}

// MergeStats reports how records were merged into problems.
type MergeStats struct {
	Records     int            `json:"records"`
	Dropped     int            `json:"dropped"` // no in-scope field (biology only)
	Problems    int            `json:"problems"`
	Merged      int            `json:"merged"`       // records folded into another record's problem
	CrossSource int            `json:"cross_source"` // problems with records from 2+ sources
	ByKey       map[string]int `json:"by_key"`       // successful unions per key type (lean, erdos, wikipedia, opg, title)
}

type unionFind struct {
	parent []int
	srcs   []map[string]bool // per root: sources in the cluster
}

func newUnionFind(recs []model.Problem) *unionFind {
	u := &unionFind{parent: make([]int, len(recs)), srcs: make([]map[string]bool, len(recs))}
	for i := range recs {
		u.parent[i] = i
		u.srcs[i] = map[string]bool{recs[i].Source: true}
	}
	return u
}

func (u *unionFind) find(i int) int {
	for u.parent[i] != i {
		u.parent[i] = u.parent[u.parent[i]]
		i = u.parent[i]
	}
	return i
}

// union joins the clusters of a and b unless that would put two different records of
// one catalogue (other than Wikipedia, whose list repeats entries) into one problem.
func (u *unionFind) union(a, b int) bool {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return false
	}
	for s := range u.srcs[ra] {
		if s != "wikipedia" && u.srcs[rb][s] {
			return false
		}
	}
	if ra > rb {
		ra, rb = rb, ra
	}
	u.parent[rb] = ra
	for s := range u.srcs[rb] {
		u.srcs[ra][s] = true
	}
	u.srcs[rb] = nil
	return true
}

func metaString(p model.Problem, k string) string {
	s, _ := p.Meta[k].(string)
	return s
}

func metaFloat(p model.Problem, k string) (float64, bool) {
	switch v := p.Meta[k].(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func metaStrings(p model.Problem, k string) []string {
	switch v := p.Meta[k].(type) {
	case []string:
		return v
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

var reOPGURL = regexp.MustCompile(`openproblemgarden\.org/op/([^/?#]+)`)

// wikiKey normalizes a Wikipedia article title or URL to a merge key.
func wikiKey(s string) string {
	if m := reWikiURL.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	if u, err := url.PathUnescape(s); err == nil {
		s = u
	}
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "_")
	if s == "" {
		return ""
	}
	r := []rune(s)
	return "wikipedia:" + strings.ToUpper(string(r[0])) + string(r[1:])
}

// mergeKeys returns the identity keys of a record (two records sharing a key are the same problem).
func mergeKeys(p model.Problem) []string {
	var keys []string
	if p.LeanName != "" {
		keys = append(keys, "lean:"+p.LeanName)
		if n, ok := erdosNumberOfLean(p.LeanName); ok {
			keys = append(keys, fmt.Sprintf("erdos:%d", n))
		}
	}
	if p.Source == "erdosproblems" {
		if n, ok := metaFloat(p, "erdos"); ok {
			keys = append(keys, fmt.Sprintf("erdos:%d", int(n)))
		}
	}
	for _, k := range []string{"wiki_article", "wiki_link"} {
		if a := metaString(p, k); a != "" {
			keys = append(keys, wikiKey(a))
		}
	}
	for _, w := range metaStrings(p, "wikipedia") {
		if k := wikiKey(w); k != "" {
			keys = append(keys, k)
		}
	}
	up := metaString(p, "upstream_url")
	if reWikiURL.MatchString(up) {
		keys = append(keys, wikiKey(up))
	}
	if m := reOPGURL.FindStringSubmatch(up); m != nil {
		keys = append(keys, "opg:"+m[1])
	}
	if p.Source == "openproblemgarden" {
		keys = append(keys, "opg:"+strings.TrimPrefix(p.ID, "opg:"))
	}
	return keys
}

// Title matching.
const (
	titleSimThreshold = 0.85
	minTitleExact     = 8  // normalized runes for an exact-title merge
	minTitleFuzzy     = 18 // normalized runes for a fuzzy-title merge
)

var reDigits = regexp.MustCompile(`\d+`)

var titleStop = map[string]bool{"a": true, "an": true, "the": true, "of": true, "for": true, "and": true, "in": true,
	"on": true, "to": true, "with": true, "is": true, "are": true, "by": true, "conjecture": true, "problem": true,
	"theorem": true, "question": true, "hypothesis": true, "s": true}

// SameTitle reports whether two problem titles name the same problem: equal after
// normalization, or shingle similarity >= 0.85 for longer titles; titles that differ in
// any number ("Erdős Problem 20" vs "… 200") never match.
func SameTitle(a, b string) bool {
	na, nb := feed.NormalizeTitle(a), feed.NormalizeTitle(b)
	if na == "" || nb == "" {
		return false
	}
	if strings.Join(reDigits.FindAllString(na, -1), ",") != strings.Join(reDigits.FindAllString(nb, -1), ",") {
		return false
	}
	la, lb := len([]rune(na)), len([]rune(nb))
	if na == nb {
		return la >= minTitleExact
	}
	if la < minTitleFuzzy || lb < minTitleFuzzy {
		return false
	}
	return feed.Jaccard(feed.TitleShingles(na), feed.TitleShingles(nb)) >= titleSimThreshold
}

// Merge folds records from all sources into canonical problems. Records that share an
// identity key (Lean name, Erdős number, Wikipedia article, Open Problem Garden slug) or a
// matching title (across different sources) become one problem; every record stays as a
// reference with its own license. Records without an in-scope field are dropped.
func Merge(recs []model.Problem) ([]model.Problem, MergeStats) {
	st := MergeStats{ByKey: map[string]int{}}
	st.Records = len(recs)
	in := make([]model.Problem, 0, len(recs))
	for _, r := range recs {
		if len(r.Fields) == 0 {
			st.Dropped++
			continue
		}
		in = append(in, r)
	}
	sort.SliceStable(in, func(i, j int) bool {
		ri, rj := rank(idOrder, in[i].Source), rank(idOrder, in[j].Source)
		if ri != rj {
			return ri < rj
		}
		return in[i].ID < in[j].ID
	})
	uf := newUnionFind(in)

	// 1. identity keys
	first := map[string]int{}
	for i, r := range in {
		for _, k := range mergeKeys(r) {
			if j, ok := first[k]; ok {
				if uf.union(j, i) {
					st.ByKey[k[:strings.IndexByte(k, ':')]]++
				}
				continue
			}
			first[k] = i
		}
	}

	// 2. titles across sources (paper questions are sentences, not names: excluded)
	type entry struct {
		idx  int
		norm string
	}
	postings := map[string][]int{}
	var entries []entry
	for i, r := range in {
		if r.Source == PaperQuestionsName {
			continue
		}
		n := feed.NormalizeTitle(r.Title)
		if len([]rune(n)) < minTitleExact {
			continue
		}
		e := len(entries)
		entries = append(entries, entry{idx: i, norm: n})
		for _, w := range uniqWords(n) {
			if !titleStop[w] {
				postings[w] = append(postings[w], e)
			}
		}
	}
	for e, en := range entries {
		ws := []string{}
		for _, w := range uniqWords(en.norm) {
			if !titleStop[w] {
				ws = append(ws, w)
			}
		}
		if len(ws) == 0 {
			continue
		}
		// candidates: entries sharing the rarest word
		sort.Slice(ws, func(a, b int) bool { return len(postings[ws[a]]) < len(postings[ws[b]]) })
		cands := postings[ws[0]]
		if len(cands) > 3000 {
			continue
		}
		for _, c := range cands {
			if c <= e {
				continue
			}
			a, b := in[en.idx], in[entries[c].idx]
			if a.Source == b.Source {
				continue
			}
			if uf.find(en.idx) == uf.find(entries[c].idx) {
				continue
			}
			if SameTitle(a.Title, b.Title) && uf.union(en.idx, entries[c].idx) {
				st.ByKey["title"]++
			}
		}
	}

	// 3. build problems
	clusters := map[int][]int{}
	for i := range in {
		r := uf.find(i)
		clusters[r] = append(clusters[r], i)
	}
	out := make([]model.Problem, 0, len(clusters))
	for _, members := range clusters {
		group := make([]model.Problem, len(members))
		for k, m := range members {
			group[k] = in[m]
		}
		p := buildProblem(group)
		if len(p.Refs) > 1 {
			sources := map[string]bool{}
			for _, r := range p.Refs {
				sources[r.Source] = true
			}
			if len(sources) > 1 {
				st.CrossSource++
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	st.Problems = len(out)
	st.Merged = len(in) - len(out)
	return out, st
}

func uniqWords(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.Fields(s) {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// pick returns the group members sorted by the given source order (stable by id).
func pick(group []model.Problem, order []string) []model.Problem {
	g := append([]model.Problem(nil), group...)
	sort.SliceStable(g, func(i, j int) bool {
		ri, rj := rank(order, g[i].Source), rank(order, g[j].Source)
		if ri != rj {
			return ri < rj
		}
		return g[i].ID < g[j].ID
	})
	return g
}

// buildProblem merges one cluster of records into a canonical problem.
func buildProblem(group []model.Problem) model.Problem {
	byID := pick(group, idOrder)
	canon := byID[0]
	p := model.Problem{
		ID:          canon.ID,
		Source:      canon.Source,
		SourceURL:   canon.SourceURL,
		License:     canon.License,
		Attribution: canon.Attribution,
		Status:      model.StatusUnknown,
		UpdatedAt:   canon.UpdatedAt,
	}
	for _, r := range pick(group, titleOrder) {
		if r.Title != "" {
			p.Title = r.Title
			break
		}
	}
	for _, r := range pick(group, statementOrder) {
		if r.Statement != "" {
			p.Statement, p.License, p.Attribution = r.Statement, r.License, r.Attribution
			if r.Source != canon.Source {
				p.SetMeta("statement_source", r.ID)
			}
			break
		}
	}
	for _, r := range pick(group, statusOrder) {
		if r.Status != "" && r.Status != model.StatusUnknown {
			p.Status = r.Status
			break
		}
	}
	var fields []model.Field
	var tags []string
	sources := map[string]bool{}
	for _, r := range byID {
		fields = append(fields, r.Fields...)
		tags = append(tags, r.Tags...)
		sources[r.Source] = true
		if r.PrizeUSD > p.PrizeUSD || (p.Prize == "" && r.Prize != "") {
			p.Prize, p.PrizeUSD = r.Prize, math.Max(r.PrizeUSD, p.PrizeUSD)
		}
		if p.LeanName == "" && r.LeanName != "" {
			p.LeanName = r.LeanName
		}
		if p.Difficulty == "" && r.Difficulty != "" {
			p.Difficulty = r.Difficulty
		}
		for k, v := range r.Meta {
			if _, ok := p.Meta[k]; !ok {
				p.SetMeta(k, v)
			}
		}
		if v, ok := metaFloat(r, "wiki_pageviews_90d"); ok {
			if cur, ok := metaFloat(p, "wiki_pageviews_90d"); !ok || v > cur {
				p.SetMeta("wiki_pageviews_90d", v)
			}
		}
		p.Refs = append(p.Refs, model.ProblemRef{ID: r.ID, Source: r.Source, URL: r.SourceURL, License: r.License, Attribution: r.Attribution})
		if r.ID != canon.ID {
			p.Aliases = append(p.Aliases, r.ID)
		}
		if r.UpdatedAt.After(p.UpdatedAt) {
			p.UpdatedAt = r.UpdatedAt
		}
	}
	p.Fields = model.NormalizeFields(fields)
	p.Tags = uniqTags(tags, 30)
	var srcs []string
	for s := range sources {
		srcs = append(srcs, s)
	}
	sort.Strings(srcs)
	p.SetMeta("sources", srcs)
	sort.Strings(p.Aliases)
	return p
}

func uniqTags(tags []string, max int) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range tags {
		t = strings.TrimSpace(t)
		k := strings.ToLower(t)
		if t == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, t)
		if len(out) == max {
			break
		}
	}
	return out
}
