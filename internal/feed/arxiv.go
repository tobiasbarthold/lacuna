package feed

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// arxivGroups are combined category feeds on rss.arxiv.org (one request each).
// Archive names (math, cond-mat, astro-ph, physics) cover all their subcategories.
var arxivGroups = []string{
	"cs.AI+cs.LG+cs.CL+cs.CV+cs.RO+stat.ML",
	"math",
	"hep-th+hep-ph+gr-qc+quant-ph+cond-mat+astro-ph+physics",
}

// Arxiv reads the daily announcement feeds from rss.arxiv.org (export.arxiv.org/api
// is not used: it blocks some networks and is meant for bulk queries).
type Arxiv struct {
	env    Env
	Base   string // default https://rss.arxiv.org/atom/
	Groups []string
}

// NewArxiv returns the arXiv source.
func NewArxiv(env Env) *Arxiv {
	return &Arxiv{env: env, Base: "https://rss.arxiv.org/atom/", Groups: arxivGroups}
}

func (a *Arxiv) Name() string { return "arxiv" }

func (a *Arxiv) Fields() []model.Field { return model.AllFields }

func (a *Arxiv) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	var out []model.Item
	var errs []string
	for _, g := range a.Groups {
		resp, err := a.env.HTTP.Get(ctx, a.Base+g, withTTL(time.Hour))
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		items, err := parseArxivFeed(resp.Body, a.env.now())
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", g, err))
			continue
		}
		out = append(out, items...)
	}
	if len(out) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("arxiv: %s", strings.Join(errs, "; "))
	}
	return dedupeByID(out), nil
}

var reArxivAbstractPrefix = regexp.MustCompile(`(?s)^\s*arXiv:\S+\s+Announce Type:\s*\S+\s*(Abstract:\s*)?`)

func parseArxivFeed(body []byte, now time.Time) ([]model.Item, error) {
	entries, err := parseSyndication(body)
	if err != nil {
		return nil, err
	}
	var out []model.Item
	for _, e := range entries {
		at := e.Extra["announce_type"]
		if strings.HasPrefix(at, "replace") {
			continue // revisions of older papers are not new developments
		}
		id, ok := ArxivIDFromString(e.ID)
		if !ok {
			if id, ok = ArxivIDFromURL(e.Link); !ok {
				continue
			}
		}
		fields := ArxivItemFields(e.Categories)
		if len(fields) == 0 || arxivIsBio(e.Categories, e.Title) {
			continue
		}
		summary := CleanText(reArxivAbstractPrefix.ReplaceAllString(e.Summary, ""))
		tags := append([]string{}, e.Categories...)
		if len(e.Categories) > 0 {
			// The feed lists the primary category first; merging sorts tags, so keep it explicitly
			// (ranking feature: internal/rank ArxivCats).
			tags = append(tags, "primary:"+strings.TrimSpace(e.Categories[0]))
		}
		if strings.Contains(summary, "github.com/") {
			tags = append(tags, "has-code")
		}
		it := model.Item{
			ID:          "arxiv:" + id,
			Kind:        model.KindPaper,
			Title:       e.Title,
			Summary:     summary,
			URL:         "https://arxiv.org/abs/" + id,
			PublishedAt: e.Published,
			Fields:      fields,
			Tags:        tags,
			Authors:     e.Authors,
			License:     licenseFromURL(e.Rights),
			Sources:     []model.SourceRef{{Source: "arxiv", Ref: id, SeenAt: now}},
		}
		if at == "cross" {
			it.Tags = append(it.Tags, "cross-list")
		}
		out = append(out, it)
	}
	return out, nil
}

// arxivAliasCross are arXiv category aliases that arXiv adds automatically next to their
// canonical twin (cs.IT ↔ math.IT, math-ph ↔ math.MP, math.ST ↔ stat.TH, math.NA ↔ cs.NA).
// As a cross-list they say nothing about the paper's field: every cs.IT paper (MIMO, UAV,
// wireless) is also math.IT, which must not put it into Mathematics.
var arxivAliasCross = map[string]bool{"math.IT": true, "math.MP": true, "stat.TH": true, "cs.NA": true}

// ArxivItemFields are the Lacuna fields of a paper with categories cats (primary first): the
// primary category's fields plus those of genuine cross-lists; alias cross-lists
// (arxivAliasCross) only count as the primary category. Papers whose primary category is
// outside Lacuna's fields and that have no genuine in-scope cross-list get no field.
func ArxivItemFields(cats []string) []model.Field {
	keep := make([]string, 0, len(cats))
	for i, c := range cats {
		if c = strings.TrimSpace(c); i > 0 && arxivAliasCross[c] {
			continue
		}
		keep = append(keep, c)
	}
	return ArxivFields(keep)
}

// ArxivFields maps arXiv categories to Lacuna fields; every category counts (the mapping the
// ranking model was trained with: features n_fields / field_id). Item fields use
// ArxivItemFields.
func ArxivFields(cats []string) []model.Field {
	var fs []model.Field
	for _, c := range cats {
		c = strings.TrimSpace(c)
		switch {
		case c == "cs.AI" || c == "cs.LG" || c == "cs.CL" || c == "cs.CV" || c == "cs.RO" || c == "cs.NE" ||
			c == "cs.MA" || c == "cs.IR" || c == "stat.ML":
			fs = append(fs, model.FieldAI)
		case strings.HasPrefix(c, "math.") || c == "math" || c == "math-ph":
			fs = append(fs, model.FieldMath)
			if c == "math-ph" || c == "math.MP" {
				fs = append(fs, model.FieldPhysics)
			}
		case strings.HasPrefix(c, "hep-") || c == "gr-qc" || c == "quant-ph" || strings.HasPrefix(c, "cond-mat") ||
			strings.HasPrefix(c, "astro-ph") || strings.HasPrefix(c, "physics.") || c == "physics" ||
			strings.HasPrefix(c, "nucl-") || strings.HasPrefix(c, "nlin"):
			if c == "physics.bio-ph" || c == "physics.med-ph" {
				continue
			}
			fs = append(fs, model.FieldPhysics)
		}
	}
	return model.NormalizeFields(fs)
}

// ArxivIsBio reports whether a paper with categories cats (primary first) and title is
// biology/medicine (out of scope); see arxivIsBio.
func ArxivIsBio(cats []string, title string) bool { return arxivIsBio(cats, title) }

// arxivIsBio drops biology/medicine: primary category in q-bio or biological/medical
// physics, or a title that is clearly about biology/medicine.
func arxivIsBio(cats []string, title string) bool {
	if len(cats) > 0 {
		p := cats[0]
		if strings.HasPrefix(p, "q-bio") || p == "physics.bio-ph" || p == "physics.med-ph" {
			return true
		}
	}
	return IsBio(title)
}

// licenseFromURL maps license URLs (dc:rights) to identifiers.
func licenseFromURL(u string) model.License {
	l := strings.ToLower(u)
	switch {
	case l == "":
		return model.LicenseUnknown
	case strings.Contains(l, "arxiv.org/licenses/nonexclusive-distrib"):
		return model.LicenseArxivNonExcl
	case strings.Contains(l, "publicdomain/zero"):
		return model.LicenseCC0
	case strings.Contains(l, "licenses/by-sa/4.0"):
		return model.LicenseCCBYSA
	case strings.Contains(l, "licenses/by/4.0"):
		return model.LicenseCCBY
	case strings.Contains(l, "licenses/by-nc-sa/4.0"):
		return "CC-BY-NC-SA-4.0"
	case strings.Contains(l, "licenses/by-nc-nd/4.0"):
		return "CC-BY-NC-ND-4.0"
	case strings.Contains(l, "licenses/by-nc/4.0"):
		return "CC-BY-NC-4.0"
	}
	return model.License(u)
}

// dedupeByID merges items with the same id within one source's result.
func dedupeByID(items []model.Item) []model.Item {
	idx := map[string]int{}
	var out []model.Item
	for _, it := range items {
		if i, ok := idx[it.ID]; ok {
			out[i].Merge(it)
			continue
		}
		idx[it.ID] = len(out)
		out = append(out, it)
	}
	return out
}
