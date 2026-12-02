package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

const ltsBase = "https://lefttosolve.com"

// LeftToSolve crawls the full lefttosolve.com catalogue (/api/problems, 200 per page,
// ~314 pages) and its physics section (/api/physics). lefttosolve aggregates other
// catalogues, so each record keeps the upstream source and that source's license.
type LeftToSolve struct {
	env         Env
	base        string
	pageSize    int
	maxPages    int
	DetailLimit int // detail requests per crawl (prize problems first); 0 disables
}

// NewLeftToSolve returns the lefttosolve source.
func NewLeftToSolve(env Env) *LeftToSolve {
	return &LeftToSolve{env: env, base: ltsBase, pageSize: 200, maxPages: 2000, DetailLimit: 40}
}

func (s *LeftToSolve) Name() string   { return "lefttosolve" }
func (s *LeftToSolve) Snapshot() bool { return true }

type ltsItem struct {
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	Source     string   `json:"source"`
	Kind       string   `json:"kind"`
	Fields     []string `json:"fields"`
	Difficulty *float64 `json:"difficulty"`
	Prize      *string  `json:"prize"`
	Excerpt    string   `json:"excerpt"`
	Solved     bool     `json:"solved"`
}

type ltsPage struct {
	Total    int `json:"total"`
	Upstream struct {
		Repo   string `json:"repo"`
		Commit string `json:"commit"`
	} `json:"upstream"`
	Items []ltsItem `json:"items"`
}

// ltsDetail holds the cheap extra fields of /api/problems/<id>.
type ltsDetail struct {
	Statement string   `json:"statement"`
	Ref       string   `json:"ref"`
	License   *string  `json:"license"`
	Fame      *float64 `json:"fame"`
	Erdos     any      `json:"erdos"`
	Tags      []string `json:"tags"`
	File      string   `json:"file"`
	Line      any      `json:"line"`
	Category  string   `json:"category"`
	Upstream  string   `json:"upstreamCommit"`
}

// Fetch pages through the whole catalogue, then the physics section, then details.
func (s *LeftToSolve) Fetch(ctx context.Context) ([]model.Problem, error) {
	var out []model.Problem
	var errs []error
	total := -1
	failedPages := 0
	for page, offset := 0, 0; page < s.maxPages; page++ {
		u := fmt.Sprintf("%s/api/problems?limit=%d&offset=%d", s.base, s.pageSize, offset)
		var p ltsPage
		if err := getJSON(ctx, s.env, u, &p, httpx.WithTTL(20*time.Hour)); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			errs = append(errs, err)
			failedPages++
			if total < 0 || failedPages > 5 {
				break // the catalogue is unreachable: stop instead of hammering it
			}
			offset += s.pageSize
			continue
		}
		if total < 0 {
			total = p.Total
		}
		for _, it := range p.Items {
			if rec, ok := ltsRecord(it, p.Upstream.Repo, p.Upstream.Commit); ok {
				out = append(out, rec)
			}
		}
		offset += len(p.Items)
		if len(p.Items) == 0 || offset >= total {
			break
		}
		if page%25 == 24 {
			s.env.logf("lefttosolve: %d/%d", offset, total)
		}
	}
	phys, err := s.fetchPhysics(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	out = append(out, phys...)
	out = dedupeRecords(out)
	if err := s.fetchDetails(ctx, out); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		if len(out) == 0 {
			return nil, errors.Join(errs...)
		}
		return out, &PartialError{Source: s.Name(), Errs: errs}
	}
	if total > 0 && len(out) < total*9/10 {
		return out, &PartialError{Source: s.Name(), Errs: []error{fmt.Errorf("got %d of %d problems", len(out), total)}}
	}
	return out, nil
}

var (
	reLeanID    = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_'!?«»]*(\.[\p{L}\p{N}_'!?«»]+)+$`)
	reErdosLean = regexp.MustCompile(`^Erdos(\d+)\.erdos_(\d+)$`)
	reMOID      = regexp.MustCompile(`^mo-(\d+)$`)
	reOEISID    = regexp.MustCompile(`^oeis-a(\d+)`)
)

// isLeanName reports whether a lefttosolve id is a formal-conjectures declaration name.
func isLeanName(id string) bool {
	for _, p := range []string{"oeis-", "mo-", "wp-", "aist-", "opg-"} {
		if strings.HasPrefix(id, p) {
			return false
		}
	}
	return reLeanID.MatchString(id)
}

// erdosNumberOfLean returns n for the main statement Erdos<n>.erdos_<n>.
func erdosNumberOfLean(name string) (int, bool) {
	m := reErdosLean.FindStringSubmatch(name)
	if m == nil || m[1] != m[2] {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// ltsLicense returns the license and attribution of an item's text from its upstream source
// (lefttosolve states them per catalogue; see docs/research/sources-and-models.md 1.4).
func ltsLicense(it ltsItem) (model.License, string, bool) {
	via := "; listed by lefttosolve.com"
	if isLeanName(it.ID) {
		return model.LicenseApache2, "Statement from google-deepmind/formal-conjectures (Apache-2.0)" + via, true
	}
	src := strings.ToLower(it.Source)
	switch {
	case strings.Contains(src, "open problem garden"):
		return model.LicenseLinkOnly, "Open Problem Garden (no license stated; link only)" + via, false
	case strings.Contains(src, "wikipedia"):
		return model.LicenseCCBYSA, "Text: Wikipedia contributors, CC BY-SA 4.0" + via, true
	case strings.Contains(src, "oeis"):
		return model.LicenseCCBYSA, "Text: OEIS Foundation, CC BY-SA 4.0" + via, true
	case strings.Contains(src, "mathoverflow"):
		return model.LicenseStackExchange, "Question text by its MathOverflow author (CC BY-SA); see the link" + via, true
	case strings.Contains(src, "ai science tracker"):
		return model.LicenseApache2, "Question from the cited paper, collected by Marcello Pichini's AI Science Tracker; " +
			"statement written for lefttosolve.com (contributions Apache-2.0)", true
	}
	return model.LicenseMetadataOnly, "From " + it.Source + via, true
}

func ltsRecord(it ltsItem, repo, commit string) (model.Problem, bool) {
	if it.ID == "" {
		return model.Problem{}, false
	}
	lic, attr, keepText := ltsLicense(it)
	p := model.Problem{
		ID:          "lts:" + it.ID,
		Title:       strings.TrimSuffix(feed.CleanText(it.Title), "."),
		Source:      "lefttosolve",
		SourceURL:   ltsBase + "/p/" + url.PathEscape(it.ID),
		License:     lic,
		Attribution: attr,
		Tags:        append([]string{}, it.Fields...),
	}
	if keepText {
		p.Statement = feed.CleanText(it.Excerpt)
	}
	switch {
	case it.Solved:
		p.Status = model.StatusSolved
	case it.Kind == "known" || it.Kind == "warmup":
		p.Status = model.StatusSolved // known = already answered; warmup = textbook exercise
	case it.Kind == "open" || it.Kind == "unformalized":
		p.Status = model.StatusOpen
	default:
		p.Status = model.StatusUnknown
	}
	if it.Prize != nil {
		p.Prize, p.PrizeUSD = parsePrize(*it.Prize)
	}
	if it.Difficulty != nil {
		p.Difficulty = strconv.FormatFloat(*it.Difficulty, 'f', -1, 64)
	}
	p.SetMeta("lts_kind", it.Kind)
	p.SetMeta("lts_source", it.Source)
	if isLeanName(it.ID) {
		p.LeanName = it.ID
		if repo != "" {
			p.SetMeta("upstream", repo+"@"+commit)
		}
	}
	if n, ok := erdosNumberOfLean(it.ID); ok {
		p.SetMeta("erdos", n)
		p.SetMeta("upstream_url", fmt.Sprintf("https://www.erdosproblems.com/%d", n))
	} else if m := reMOID.FindStringSubmatch(it.ID); m != nil {
		p.SetMeta("upstream_url", "https://mathoverflow.net/questions/"+m[1])
	} else if m := reOEISID.FindStringSubmatch(it.ID); m != nil {
		p.SetMeta("upstream_url", "https://oeis.org/A"+m[1])
	}
	// Fields: lefttosolve is a mathematics catalogue; physics/AI/biology from its field names.
	fs := []model.Field{model.FieldMath}
	bio := 0
	for _, f := range it.Fields {
		if rePhysics.MatchString(f) {
			fs = append(fs, model.FieldPhysics)
		}
		if isBiology(f) {
			bio++
		}
	}
	if bio > 0 && bio == len(it.Fields) {
		p.Fields = nil // biology only: out of scope (dropped by the crawl)
	} else {
		p.Fields = withAI(fs, p.Title, strings.Join(it.Fields, " "))
	}
	if strings.EqualFold(it.Source, "Open Problem Garden") {
		p.Tags = append(p.Tags, "Open Problem Garden")
	}
	return p, true
}

// fetchPhysics reads /api/physics (empty as of 2026-12; parsed defensively so problems
// appear automatically once the community section publishes some).
func (s *LeftToSolve) fetchPhysics(ctx context.Context) ([]model.Problem, error) {
	var env struct {
		Count    int               `json:"count"`
		Problems []json.RawMessage `json:"problems"`
	}
	if err := getJSON(ctx, s.env, s.base+"/api/physics", &env, httpx.WithTTL(20*time.Hour)); err != nil {
		return nil, fmt.Errorf("lefttosolve physics: %w", err)
	}
	var out []model.Problem
	for _, raw := range env.Problems {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		id := firstString(m, "id", "slug")
		title := firstString(m, "title", "name")
		if id == "" || title == "" {
			continue
		}
		p := model.Problem{
			ID:          "lts:physics/" + id,
			Title:       feed.CleanText(title),
			Statement:   feed.CleanText(firstString(m, "statement", "summary", "excerpt", "description")),
			Fields:      withAI([]model.Field{model.FieldPhysics}, title),
			Status:      model.StatusOpen,
			Source:      "lefttosolve",
			SourceURL:   ltsBase + "/physics/p/" + url.PathEscape(id),
			License:     model.LicenseApache2,
			Attribution: "lefttosolve.com physics catalogue (community contributions, Apache-2.0)",
		}
		switch strings.ToLower(firstString(m, "status", "state")) {
		case "solved", "proved", "disproved", "closed", "verified":
			p.Status = model.StatusSolved
		}
		if pr := firstString(m, "prize"); pr != "" {
			p.Prize, p.PrizeUSD = parsePrize(pr)
		}
		if l := firstString(m, "license"); l != "" {
			p.Attribution += "; stated license: " + l
		}
		p.SetMeta("lts_kind", "physics")
		out = append(out, p)
	}
	return out, nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		switch v := m[k].(type) {
		case string:
			if v != "" {
				return v
			}
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return ""
}

// fetchDetails enriches the DetailLimit highest-prize problems with their detail record
// (statement, upstream reference, fame). Details are cached for a week.
func (s *LeftToSolve) fetchDetails(ctx context.Context, recs []model.Problem) error {
	if s.DetailLimit <= 0 {
		return nil
	}
	idx := make([]int, 0, len(recs))
	for i, r := range recs {
		if r.PrizeUSD > 0 && strings.HasPrefix(r.ID, "lts:") && !strings.HasPrefix(r.ID, "lts:physics/") {
			idx = append(idx, i)
		}
	}
	sort.SliceStable(idx, func(a, b int) bool { return recs[idx[a]].PrizeUSD > recs[idx[b]].PrizeUSD })
	if len(idx) > s.DetailLimit {
		idx = idx[:s.DetailLimit]
	}
	var errs []error
	for _, i := range idx {
		id := strings.TrimPrefix(recs[i].ID, "lts:")
		var d ltsDetail
		if err := getJSON(ctx, s.env, s.base+"/api/problems/"+url.PathEscape(id), &d, httpx.WithTTL(7*24*time.Hour)); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			errs = append(errs, err)
			if len(errs) > 3 {
				break
			}
			continue
		}
		applyLTSDetail(&recs[i], d)
	}
	return errors.Join(errs...)
}

func applyLTSDetail(p *model.Problem, d ltsDetail) {
	if d.Statement != "" && p.License != model.LicenseLinkOnly {
		p.Statement = feed.CleanText(d.Statement)
	}
	if d.Ref != "" {
		p.SetMeta("upstream_url", d.Ref)
	}
	if d.License != nil && *d.License != "" {
		p.Attribution = *d.License + "; listed by lefttosolve.com"
	}
	if d.Fame != nil {
		p.SetMeta("lts_fame", *d.Fame)
	}
	if d.Category != "" {
		p.SetMeta("fc_category", d.Category)
	}
	if d.File != "" {
		p.SetMeta("fc_file", d.File)
	}
	switch v := d.Erdos.(type) {
	case float64:
		p.SetMeta("erdos", int(v))
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			p.SetMeta("erdos", n)
		}
	}
	p.Tags = append(p.Tags, d.Tags...)
}
