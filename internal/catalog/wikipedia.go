package catalog

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// WikiList configures one "List of unsolved problems in …" page.
type WikiList struct {
	Page    string         // page title with underscores
	Field   model.Field    // field of every entry
	Include []string       // top-level (==) sections whose bullets are problems
	Extra   []string       // deeper section titles included wherever they are (e.g. Millennium Prize Problems)
	Exclude *regexp.Regexp // section titles to skip (solved, biology)
}

// DefaultWikiLists are the mathematics and physics lists.
var DefaultWikiLists = []WikiList{
	{Page: "List_of_unsolved_problems_in_mathematics", Field: model.FieldMath,
		Include: []string{"Unsolved problems"}, Extra: []string{"Millennium Prize Problems"},
		Exclude: regexp.MustCompile(`(?i)solved since|rapidly solved|biolog`)},
	{Page: "List_of_unsolved_problems_in_physics", Field: model.FieldPhysics,
		Include: []string{"List by topic"},
		Exclude: regexp.MustCompile(`(?i)solved in the past|rapidly solved|biophysics|biolog`)},
}

const (
	wikiAPI       = "https://en.wikipedia.org/w/api.php"
	wikiPageviews = "https://wikimedia.org/api/rest_v1/metrics/pageviews/per-article/en.wikipedia/all-access/user/"
)

// Wikipedia parses the Wikipedia lists of unsolved problems (CC BY-SA 4.0) into one
// record per bullet, with the section path as tags, and adds the last 90 days of
// pageviews for entries that link to their own article (fame signal).
type Wikipedia struct {
	env       Env
	lists     []WikiList
	api       string
	pageviews string
	Pageviews bool
	// PageviewLimit caps pageview requests (0 = every linked article); used by smoke tests.
	PageviewLimit int
}

// NewWikipedia returns the Wikipedia lists source.
func NewWikipedia(env Env) *Wikipedia {
	return &Wikipedia{env: env, lists: DefaultWikiLists, api: wikiAPI, pageviews: wikiPageviews, Pageviews: true}
}

func (s *Wikipedia) Name() string   { return "wikipedia" }
func (s *Wikipedia) Snapshot() bool { return true }

// Fetch reads both lists, resolves article redirects and fetches pageviews.
func (s *Wikipedia) Fetch(ctx context.Context) ([]model.Problem, error) {
	var out []model.Problem
	var errs []error
	for _, l := range s.lists {
		var resp struct {
			Parse struct {
				Title    string `json:"title"`
				RevID    int64  `json:"revid"`
				Wikitext string `json:"wikitext"`
			} `json:"parse"`
			Error *struct {
				Info string `json:"info"`
			} `json:"error"`
		}
		u := s.api + "?action=parse&page=" + url.QueryEscape(l.Page) + "&prop=wikitext%7Crevid&redirects=1&format=json&formatversion=2"
		if err := getJSON(ctx, s.env, u, &resp, httpx.WithTTL(20*time.Hour)); err != nil {
			errs = append(errs, err)
			continue
		}
		if resp.Error != nil || resp.Parse.Wikitext == "" {
			errs = append(errs, fmt.Errorf("wikipedia %s: empty parse result", l.Page))
			continue
		}
		out = append(out, ParseWikiList(l, resp.Parse.Wikitext, resp.Parse.RevID)...)
	}
	if len(out) > 0 && s.Pageviews {
		if err := s.addPageviews(ctx, out); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		if len(out) == 0 {
			return nil, errors.Join(errs...)
		}
		return out, &PartialError{Source: s.Name(), Errs: errs}
	}
	return out, nil
}

var (
	reWikiComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	reWikiRefSelf  = regexp.MustCompile(`(?is)<ref[^>]*/>`)
	reWikiRef      = regexp.MustCompile(`(?is)<ref[^>]*>.*?</ref>`)
	reWikiMath     = regexp.MustCompile(`(?is)<math[^>]*>(.*?)</math>`)
	reWikiTemplate = regexp.MustCompile(`\{\{([^{}]*)\}\}`)
	reWikiLink     = regexp.MustCompile(`\[\[([^\[\]]*)\]\]`)
	reWikiExtLink  = regexp.MustCompile(`\[https?://[^\s\]]+\s*([^\]]*)\]`)
	reWikiTag      = regexp.MustCompile(`<[^>]+>`)
	reWikiHeading  = regexp.MustCompile(`^(={2,6})\s*(.*?)\s*={2,6}\s*$`)
	reWikiBold     = regexp.MustCompile(`'''(.+?)'''`)
	reFirstLink    = regexp.MustCompile(`^\[\[([^\[\]|]*)(?:\|([^\[\]]*))?\]\]`)
)

// keptTemplates render their last argument as text; all other templates are dropped.
var keptTemplates = map[string]bool{"math": true, "mvar": true, "tmath": true, "nowrap": true, "var": true, "em": true,
	"sub": true, "sup": true, "abs": true, "overline": true, "bra": true, "ket": true, "braket": true, "val": true}

// stripTemplates removes {{templates}} innermost first (keeping math-like ones' text)
// and the citation/comment markup that may span lines.
func stripWikiMarkup(s string) string {
	s = reWikiComment.ReplaceAllString(s, "")
	s = reWikiRefSelf.ReplaceAllString(s, "")
	s = reWikiRef.ReplaceAllString(s, "")
	s = reWikiMath.ReplaceAllString(s, "$$$1$$")
	for i := 0; i < 10; i++ {
		n := reWikiTemplate.ReplaceAllStringFunc(s, func(t string) string {
			body := t[2 : len(t)-2]
			parts := strings.Split(body, "|")
			name := strings.ToLower(strings.TrimSpace(parts[0]))
			if keptTemplates[name] && len(parts) > 1 {
				last := parts[len(parts)-1]
				if k := strings.Index(last, "="); k >= 0 && k < 6 && !strings.ContainsAny(last[:k], " ") {
					last = last[k+1:]
				}
				return last
			}
			if name == "=" {
				return "="
			}
			return ""
		})
		if n == s {
			break
		}
		s = n
	}
	return s
}

// wikiPlain renders a (template-free) wikitext fragment as plain text.
func wikiPlain(s string) string {
	for i := 0; i < 5; i++ {
		n := reWikiLink.ReplaceAllStringFunc(s, func(l string) string {
			body := l[2 : len(l)-2]
			lower := strings.ToLower(body)
			if strings.HasPrefix(lower, "file:") || strings.HasPrefix(lower, "image:") || strings.HasPrefix(lower, "category:") {
				return ""
			}
			if k := strings.LastIndex(body, "|"); k >= 0 {
				return body[k+1:]
			}
			return body
		})
		if n == s {
			break
		}
		s = n
	}
	s = reWikiExtLink.ReplaceAllString(s, "$1")
	s = strings.ReplaceAll(s, "'''", "")
	s = strings.ReplaceAll(s, "''", "")
	s = reWikiTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

// wikiTitle normalizes a link target to an article title with underscores ("" for
// non-article links). The first letter is upper-cased as MediaWiki does.
func wikiTitle(target string) string {
	t := strings.TrimSpace(target)
	if t == "" || strings.Contains(t, "#") || strings.Contains(t, ":") {
		return ""
	}
	r := []rune(strings.ReplaceAll(t, " ", "_"))
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

func wikiAnchor(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), " ", "_")
}

// ParseWikiList turns a list page's wikitext into one record per bullet inside the
// configured sections. revid is the page revision used for attribution.
func ParseWikiList(l WikiList, wikitext string, revid int64) []model.Problem {
	text := stripWikiMarkup(wikitext)
	pageTitle := strings.ReplaceAll(l.Page, "_", " ")
	permalink := fmt.Sprintf("https://en.wikipedia.org/w/index.php?title=%s&oldid=%d", url.QueryEscape(l.Page), revid)
	attribution := fmt.Sprintf("From %q by Wikipedia contributors (%s), CC BY-SA 4.0 "+
		"(https://creativecommons.org/licenses/by-sa/4.0/); text shortened", pageTitle, permalink)
	var (
		path    []string // section titles by level (index 0 = level 2)
		out     []model.Problem
		ids     = map[string]int{}
		parents []string // id of the last entry per bullet depth
	)
	for _, line := range strings.Split(text, "\n") {
		if m := reWikiHeading.FindStringSubmatch(line); m != nil {
			lvl := len(m[1]) - 2
			title := wikiPlain(m[2])
			if lvl < len(path) {
				path = path[:lvl]
			}
			for len(path) < lvl {
				path = append(path, "")
			}
			path = append(path, title)
			parents = nil
			continue
		}
		if !strings.HasPrefix(line, "*") || !wikiSectionIncluded(l, path) {
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, "*:"))
		body := strings.TrimSpace(line[depth:])
		if body == "" {
			continue
		}
		article, display := "", ""
		if m := reFirstLink.FindStringSubmatch(body); m != nil {
			article = wikiTitle(m[1])
			display = m[1]
			if m[2] != "" {
				display = m[2]
			}
			// a link followed directly by letters ("[[Black hole]]s") is a plural, still the article
		}
		plain := wikiPlain(body)
		if len([]rune(plain)) < 4 {
			continue
		}
		title := ""
		if k := strings.Index(plain, ": "); k > 0 && k <= 150 && (k <= 80 || display == "") {
			title = plain[:k]
		} else if display != "" {
			title = wikiPlain(display)
			if !strings.HasPrefix(plain, title) {
				title = ""
			}
		}
		if title == "" {
			if m := reWikiBold.FindStringSubmatch(body); m != nil && strings.Index(body, m[0]) < 40 {
				title = wikiPlain(m[1])
			}
		}
		if title == "" {
			title = feed.Truncate(plain, 120)
		}
		anchor := article
		if anchor == "" {
			anchor = slug(title)
		}
		id := "wiki:" + l.Page + "#" + anchor
		ids[id]++
		if n := ids[id]; n > 1 {
			id = fmt.Sprintf("%s~%d", id, n)
		}
		var tags []string
		for _, sct := range path[1:] {
			if sct != "" {
				tags = append(tags, sct)
			}
		}
		section := ""
		if len(path) > 0 {
			section = path[len(path)-1]
		}
		p := model.Problem{
			ID:          id,
			Title:       title,
			Statement:   feed.Truncate(plain, 300),
			Fields:      withAI([]model.Field{l.Field}, plain),
			Tags:        tags,
			Status:      model.StatusOpen,
			Source:      "wikipedia",
			SourceURL:   "https://en.wikipedia.org/wiki/" + l.Page + "#" + url.PathEscape(wikiAnchor(section)),
			License:     model.LicenseCCBYSA,
			Attribution: attribution,
		}
		p.SetMeta("wiki_page", l.Page)
		p.SetMeta("wiki_revid", revid)
		p.SetMeta("wiki_section", strings.Join(tags, " > "))
		if article != "" {
			p.SetMeta("wiki_article", article)
			p.SetMeta("article_url", "https://en.wikipedia.org/wiki/"+url.PathEscape(article))
		}
		for len(parents) > depth {
			parents = parents[:len(parents)-1]
		}
		if depth > 1 && len(parents) >= depth-1 && parents[depth-2] != "" {
			p.SetMeta("parent", parents[depth-2])
		}
		for len(parents) < depth {
			parents = append(parents, "")
		}
		parents[depth-1] = id
		out = append(out, p)
	}
	return out
}

func wikiSectionIncluded(l WikiList, path []string) bool {
	if len(path) == 0 {
		return false
	}
	for _, s := range path {
		if s != "" && l.Exclude != nil && l.Exclude.MatchString(s) {
			return false
		}
	}
	for _, inc := range l.Include {
		if strings.EqualFold(path[0], inc) {
			return true
		}
	}
	for _, s := range path[1:] {
		for _, e := range l.Extra {
			if strings.EqualFold(s, e) {
				return true
			}
		}
	}
	return false
}

// slug makes an id-safe anchor from a title.
func slug(s string) string {
	n := feed.NormalizeTitle(s)
	if r := []rune(n); len(r) > 80 {
		n = string(r[:80])
	}
	return strings.ReplaceAll(strings.TrimSpace(n), " ", "_")
}

// addPageviews resolves article redirects (50 titles per query) and stores the summed
// daily user pageviews of the last 90 days in meta wiki_pageviews_90d.
func (s *Wikipedia) addPageviews(ctx context.Context, recs []model.Problem) error {
	var titles []string
	seen := map[string]bool{}
	for _, r := range recs {
		if a, _ := r.Meta["wiki_article"].(string); a != "" && !seen[a] {
			seen[a] = true
			titles = append(titles, a)
		}
	}
	sort.Strings(titles)
	if s.PageviewLimit > 0 && len(titles) > s.PageviewLimit {
		titles = titles[:s.PageviewLimit]
	}
	target := map[string]string{}
	var errs []error
	for i := 0; i < len(titles); i += 50 {
		batch := titles[i:min(i+50, len(titles))]
		var q struct {
			Query struct {
				Normalized []struct{ From, To string } `json:"normalized"`
				Redirects  []struct{ From, To string } `json:"redirects"`
			} `json:"query"`
		}
		u := s.api + "?action=query&redirects=1&format=json&formatversion=2&titles=" + url.QueryEscape(strings.Join(batch, "|"))
		if err := getJSON(ctx, s.env, u, &q, httpx.WithTTL(20*time.Hour)); err != nil {
			errs = append(errs, err)
			continue
		}
		norm := map[string]string{}
		for _, n := range q.Query.Normalized {
			norm[n.From] = n.To
		}
		red := map[string]string{}
		for _, r := range q.Query.Redirects {
			red[r.From] = r.To
		}
		for _, t := range batch {
			cur := strings.ReplaceAll(t, "_", " ")
			if n, ok := norm[cur]; ok {
				cur = n
			} else if n, ok := norm[t]; ok {
				cur = n
			}
			if r, ok := red[cur]; ok {
				cur = r
			}
			target[t] = strings.ReplaceAll(cur, " ", "_")
		}
	}
	end := s.env.now().AddDate(0, 0, -1)
	start := end.AddDate(0, 0, -89)
	views := map[string]float64{}
	fails := 0
	for _, t := range titles {
		art := target[t]
		if art == "" {
			art = t
		}
		if _, ok := views[art]; ok {
			continue
		}
		u := s.pageviews + url.PathEscape(art) + "/daily/" + start.Format("20060102") + "/" + end.Format("20060102")
		var pv struct {
			Items []struct {
				Views float64 `json:"views"`
			} `json:"items"`
		}
		err := getJSON(ctx, s.env, u, &pv, httpx.WithTTL(20*time.Hour))
		var se *httpx.StatusError
		switch {
		case errors.As(err, &se) && se.Code == 404:
			views[art] = 0 // no data for this title
			continue
		case err != nil:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fails++
			if fails <= 3 {
				errs = append(errs, err)
			}
			if fails > 20 {
				errs = append(errs, fmt.Errorf("pageviews: giving up after %d failures", fails))
				goto assign
			}
			continue
		}
		sum := 0.0
		for _, it := range pv.Items {
			sum += it.Views
		}
		views[art] = sum
	}
assign:
	for i := range recs {
		a, _ := recs[i].Meta["wiki_article"].(string)
		if a == "" {
			continue
		}
		art := target[a]
		if art == "" {
			art = a
		}
		if art != a {
			recs[i].SetMeta("wiki_link", a)
			recs[i].SetMeta("wiki_article", art)
			recs[i].SetMeta("article_url", "https://en.wikipedia.org/wiki/"+url.PathEscape(art))
		}
		if v, ok := views[art]; ok {
			recs[i].SetMeta("wiki_pageviews_90d", v)
		}
	}
	return errors.Join(errs...)
}
