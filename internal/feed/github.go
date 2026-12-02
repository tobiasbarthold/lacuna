package feed

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// ---- Search API: new repos with star velocity ----

// GitHubSearch finds recently created repositories with many stars via the
// search API (keyless: 10 requests/minute; GITHUB_TOKEN raises the limit).
type GitHubSearch struct {
	env     Env
	Base    string // default https://api.github.com
	Queries []ghQuery
}

type ghQuery struct {
	Extra string      // extra qualifiers, e.g. "topic:physics"
	Stars int         // minimum stars
	Field model.Field // field implied by the query ("" = classify by text)
}

// NewGitHubSearch returns the GitHub search source.
func NewGitHubSearch(env Env) *GitHubSearch {
	return &GitHubSearch{env: env, Base: "https://api.github.com", Queries: []ghQuery{
		{Extra: "", Stars: 15},
		{Extra: "topic:machine-learning", Stars: 3, Field: model.FieldAI},
		{Extra: "topic:mathematics", Stars: 2, Field: model.FieldMath},
		{Extra: "topic:lean4", Stars: 2, Field: model.FieldMath},
		{Extra: "topic:physics", Stars: 2, Field: model.FieldPhysics},
		{Extra: "topic:quantum-computing", Stars: 2, Field: model.FieldPhysics},
	}}
}

func (g *GitHubSearch) Name() string          { return "github" }
func (g *GitHubSearch) Fields() []model.Field { return model.AllFields }

type ghRepo struct {
	FullName    string   `json:"full_name"`
	HTMLURL     string   `json:"html_url"`
	Description string   `json:"description"`
	Topics      []string `json:"topics"`
	Stars       float64  `json:"stargazers_count"`
	Forks       float64  `json:"forks_count"`
	CreatedAt   string   `json:"created_at"`
	Language    string   `json:"language"`
	Fork        bool     `json:"fork"`
	License     *struct {
		SPDX string `json:"spdx_id"`
	} `json:"license"`
}

type ghSearchResponse struct {
	TotalCount int      `json:"total_count"`
	Items      []ghRepo `json:"items"`
}

func (g *GitHubSearch) opts() []httpx.Option {
	o := []httpx.Option{httpx.WithHeader("Accept", "application/vnd.github+json"),
		httpx.WithHeader("X-GitHub-Api-Version", "2022-11-28"), withTTL(time.Hour)}
	if g.env.GitHubToken != "" {
		o = append(o, httpx.WithHeader("Authorization", "Bearer "+g.env.GitHubToken))
	}
	return o
}

func (g *GitHubSearch) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	now := g.env.now()
	// New repos keep gaining stars for days: always look back at least a week.
	from := since
	if wk := now.AddDate(0, 0, -7); from.IsZero() || from.After(wk) {
		from = wk
	}
	if floor := now.AddDate(0, 0, -30); from.Before(floor) {
		from = floor
	}
	var out []model.Item
	var errs []string
	for _, qq := range g.Queries {
		q := fmt.Sprintf("created:>%s stars:>=%d", from.Format("2006-01-02"), qq.Stars)
		if qq.Extra != "" {
			q += " " + qq.Extra
		}
		v := url.Values{}
		v.Set("q", q)
		v.Set("sort", "stars")
		v.Set("order", "desc")
		v.Set("per_page", "100")
		var r ghSearchResponse
		if err := getJSON(ctx, g.env, g.Base+"/search/repositories?"+v.Encode(), &r, g.opts()...); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		out = append(out, ghReposToItems(r.Items, qq.Field, now)...)
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("github: %s", strings.Join(errs, "; "))
	}
	return dedupeByID(out), nil
}

func ghReposToItems(repos []ghRepo, field model.Field, now time.Time) []model.Item {
	var out []model.Item
	for _, r := range repos {
		repo, ok := GitHubRepoFromURL(r.HTMLURL)
		if !ok || r.Fork {
			continue
		}
		text := strings.NewReplacer("-", " ", "_", " ", "/", " ").Replace(r.FullName) + " " + r.Description + " " +
			strings.ReplaceAll(strings.Join(r.Topics, " "), "-", " ")
		if IsBio(r.Description) || IsBio(strings.Join(r.Topics, " ")) {
			continue
		}
		fields := Classify(text, 1)
		if field != "" {
			fields = model.NormalizeFields(append(fields, field))
		}
		if len(fields) == 0 {
			continue
		}
		created := parseTime(r.CreatedAt)
		tags := append([]string{}, r.Topics...)
		if r.Language != "" {
			tags = append(tags, "lang:"+strings.ToLower(r.Language))
		}
		var lic model.License
		if r.License != nil && r.License.SPDX != "" && r.License.SPDX != "NOASSERTION" {
			lic = model.License(r.License.SPDX)
		}
		it := model.Item{
			ID:          "gh:" + repo,
			Kind:        model.KindRepo,
			Title:       r.FullName,
			Summary:     CleanText(r.Description),
			URL:         "https://github.com/" + r.FullName,
			PublishedAt: created,
			Fields:      fields,
			Tags:        tags,
			License:     lic,
			Sources:     []model.SourceRef{{Source: "github", Ref: r.FullName, SeenAt: now}},
		}
		it.SetSignal("gh_stars", r.Stars)
		it.SetSignal("gh_forks", r.Forks)
		if !created.IsZero() {
			days := math.Max(now.Sub(created).Hours()/24, 1)
			it.SetSignal("gh_star_velocity", math.Round(r.Stars/days*100)/100)
		}
		out = append(out, it)
	}
	return out
}

// ---- Trending page (second signal) ----

// GitHubTrending parses https://github.com/trending (daily is the default range) once per crawl.
// robots.txt allows /trending but disallows "/*?since=*", so no query string is sent.
type GitHubTrending struct {
	env  Env
	Base string // default https://github.com
}

// NewGitHubTrending returns the GitHub trending source.
func NewGitHubTrending(env Env) *GitHubTrending {
	return &GitHubTrending{env: env, Base: "https://github.com"}
}

func (g *GitHubTrending) Name() string          { return "github-trending" }
func (g *GitHubTrending) Fields() []model.Field { return model.AllFields }

func (g *GitHubTrending) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	resp, err := g.env.HTTP.Get(ctx, g.Base+"/trending", httpx.WithHeader("Accept", "text/html"), withTTL(time.Hour))
	if err != nil {
		return nil, fmt.Errorf("github-trending: %w", err)
	}
	return parseGitHubTrending(resp.Body, g.env.now()), nil
}

var (
	reTrendRepo  = regexp.MustCompile(`(?s)<h2[^>]*>.*?href="/([^"/]+/[^"/]+)"`)
	reTrendDesc  = regexp.MustCompile(`(?s)<p class="col-9[^"]*">(.*?)</p>`)
	reTrendLang  = regexp.MustCompile(`itemprop="programmingLanguage">([^<]+)<`)
	reTrendStars = regexp.MustCompile(`(?s)href="/[^"]+/stargazers"[^>]*>.*?</svg>\s*([\d,]+)`)
	reTrendForks = regexp.MustCompile(`(?s)href="/[^"]+/forks"[^>]*>.*?</svg>\s*([\d,]+)`)
	reTrendToday = regexp.MustCompile(`([\d,]+)\s+stars?\s+today`)
)

func atof(s string) float64 {
	f, _ := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)
	return f
}

func parseGitHubTrending(body []byte, now time.Time) []model.Item {
	var out []model.Item
	blocks := strings.Split(string(body), `<article class="Box-row">`)
	for _, b := range blocks[1:] {
		m := reTrendRepo.FindStringSubmatch(b)
		if m == nil {
			continue
		}
		full := m[1]
		repo, ok := GitHubRepoFromURL("https://github.com/" + full)
		if !ok {
			continue
		}
		desc := ""
		if d := reTrendDesc.FindStringSubmatch(b); d != nil {
			desc = StripHTML(d[1])
		}
		if IsBio(desc) {
			continue
		}
		text := strings.NewReplacer("-", " ", "_", " ", "/", " ").Replace(full) + " " + desc
		fields := Classify(text, 1)
		if len(fields) == 0 {
			continue
		}
		var tags []string
		if l := reTrendLang.FindStringSubmatch(b); l != nil {
			tags = append(tags, "lang:"+strings.ToLower(strings.TrimSpace(l[1])))
		}
		tags = append(tags, "gh-trending")
		it := model.Item{
			ID:      "gh:" + repo,
			Kind:    model.KindRepo,
			Title:   full,
			Summary: desc,
			URL:     "https://github.com/" + full,
			Fields:  fields,
			Tags:    tags,
			Sources: []model.SourceRef{{Source: "github-trending", Ref: full, SeenAt: now}},
		}
		if s := reTrendStars.FindStringSubmatch(b); s != nil {
			it.SetSignal("gh_stars", atof(s[1]))
		}
		if f := reTrendForks.FindStringSubmatch(b); f != nil {
			it.SetSignal("gh_forks", atof(f[1]))
		}
		if t := reTrendToday.FindStringSubmatch(b); t != nil {
			it.SetSignal("gh_stars_today", atof(t[1]))
		}
		out = append(out, it)
	}
	return out
}
