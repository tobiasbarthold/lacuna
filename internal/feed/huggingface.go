package feed

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// ---- Daily papers ----

// HFPapers reads https://huggingface.co/api/daily_papers (community-curated arXiv papers).
type HFPapers struct {
	env  Env
	Base string // default https://huggingface.co
}

// NewHFPapers returns the Hugging Face daily papers source.
func NewHFPapers(env Env) *HFPapers { return &HFPapers{env: env, Base: "https://huggingface.co"} }

func (h *HFPapers) Name() string          { return "hf-papers" }
func (h *HFPapers) Fields() []model.Field { return fieldsOf(model.FieldAI) }

type hfDailyPaper struct {
	Paper struct {
		ID          string   `json:"id"`
		Title       string   `json:"title"`
		Summary     string   `json:"summary"`
		Upvotes     float64  `json:"upvotes"`
		GithubRepo  string   `json:"githubRepo"`
		GithubStars float64  `json:"githubStars"`
		AIKeywords  []string `json:"ai_keywords"`
		PublishedAt string   `json:"publishedAt"`
		Authors     []struct {
			Name string `json:"name"`
		} `json:"authors"`
	} `json:"paper"`
	PublishedAt string  `json:"publishedAt"`
	Title       string  `json:"title"`
	NumComments float64 `json:"numComments"`
}

func (h *HFPapers) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	now := h.env.now()
	urls := []string{h.Base + "/api/daily_papers?limit=100"}
	// The default list covers roughly the last week; older gaps are filled per day.
	if since.Before(now.AddDate(0, 0, -5)) {
		for _, d := range daysBetween(since, now.AddDate(0, 0, -5), 14) {
			urls = append(urls, h.Base+"/api/daily_papers?limit=100&date="+d)
		}
	}
	var out []model.Item
	for i, u := range urls {
		var papers []hfDailyPaper
		if err := getJSON(ctx, h.env, u, &papers, withTTL(30*time.Minute)); err != nil {
			if i == 0 {
				return nil, fmt.Errorf("hf-papers: %w", err)
			}
			continue
		}
		out = append(out, hfPapersToItems(papers, now)...)
	}
	return dedupeByID(out), nil
}

func hfPapersToItems(papers []hfDailyPaper, now time.Time) []model.Item {
	var out []model.Item
	for _, p := range papers {
		id, ok := ArxivIDFromString(p.Paper.ID)
		if !ok {
			continue
		}
		title := CleanText(firstNonEmpty(p.Paper.Title, p.Title))
		if title == "" || IsBio(title) {
			continue
		}
		tags := []string{"hf-daily"}
		for _, k := range p.Paper.AIKeywords {
			if k = strings.TrimSpace(k); k != "" && len(tags) < 16 {
				tags = append(tags, strings.ToLower(k))
			}
		}
		if p.Paper.GithubRepo != "" {
			tags = append(tags, "has-code")
		}
		var authors []string
		for _, a := range p.Paper.Authors {
			if a.Name != "" {
				authors = append(authors, a.Name)
			}
		}
		it := model.Item{
			ID:          "arxiv:" + id,
			Kind:        model.KindPaper,
			Title:       title,
			Summary:     CleanText(p.Paper.Summary),
			URL:         "https://arxiv.org/abs/" + id,
			PublishedAt: parseTime(firstNonEmpty(p.Paper.PublishedAt, p.PublishedAt)),
			Fields:      fieldsOf(model.FieldAI),
			Tags:        tags,
			Authors:     authors,
			Sources:     []model.SourceRef{{Source: "hf-papers", Ref: id, SeenAt: now}},
			Aliases:     []string{URLKey("https://huggingface.co/papers/" + id)},
		}
		it.SetSignal("hf_upvotes", p.Paper.Upvotes)
		it.SetSignal("hf_comments", p.NumComments)
		if p.Paper.GithubRepo != "" {
			it.SetSignal("hf_github_stars", p.Paper.GithubStars)
		}
		out = append(out, it)
	}
	return out
}

// ---- Trending models ----

// HFModels reads trending models from https://huggingface.co/api/models?sort=trendingScore.
type HFModels struct {
	env   Env
	Base  string
	Limit int
}

// NewHFModels returns the Hugging Face trending models source.
func NewHFModels(env Env) *HFModels {
	return &HFModels{env: env, Base: "https://huggingface.co", Limit: 100}
}

func (h *HFModels) Name() string          { return "hf-models" }
func (h *HFModels) Fields() []model.Field { return fieldsOf(model.FieldAI) }

type hfModel struct {
	ID            string   `json:"id"`
	Likes         float64  `json:"likes"`
	Downloads     float64  `json:"downloads"`
	TrendingScore float64  `json:"trendingScore"`
	PipelineTag   string   `json:"pipeline_tag"`
	Tags          []string `json:"tags"`
	CreatedAt     string   `json:"createdAt"`
	LastModified  string   `json:"lastModified"`
}

func (h *HFModels) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	q := url.Values{}
	q.Set("sort", "trendingScore")
	q.Set("limit", fmt.Sprint(h.Limit))
	for _, e := range []string{"likes", "downloads", "pipeline_tag", "tags", "createdAt", "trendingScore", "lastModified"} {
		q.Add("expand[]", e)
	}
	var models []hfModel
	if err := getJSON(ctx, h.env, h.Base+"/api/models?"+q.Encode(), &models, withTTL(30*time.Minute)); err != nil {
		return nil, fmt.Errorf("hf-models: %w", err)
	}
	return hfModelsToItems(models, h.env.now()), nil
}

// hfBioTags mark biology/medical models (out of scope).
var hfBioTags = []string{"biology", "medical", "medicine", "clinical", "protein", "genomic", "dna", "rna",
	"chemistry-bio", "biomedical", "healthcare", "pathology", "radiology", "single-cell", "bio"}

func hfModelIsBio(m hfModel) bool {
	for _, t := range m.Tags {
		lt := strings.ToLower(t)
		for _, b := range hfBioTags {
			if lt == b || strings.HasPrefix(lt, b+"-") || strings.HasSuffix(lt, "-"+b) {
				return true
			}
		}
	}
	return IsBio(strings.NewReplacer("/", " ", "-", " ", "_", " ").Replace(m.ID))
}

func hfModelsToItems(models []hfModel, now time.Time) []model.Item {
	var out []model.Item
	for _, m := range models {
		if m.ID == "" || hfModelIsBio(m) {
			continue
		}
		var tags []string
		var lic model.License
		if m.PipelineTag != "" {
			tags = append(tags, m.PipelineTag)
		}
		for _, t := range m.Tags {
			switch {
			case strings.HasPrefix(t, "license:"):
				lic = model.License(strings.TrimPrefix(t, "license:"))
			case strings.HasPrefix(t, "region:"), strings.HasPrefix(t, "base_model:"), strings.HasPrefix(t, "dataset:"),
				strings.HasPrefix(t, "deploy:"), t == "endpoints_compatible", t == "autotrain_compatible", t == "text-generation-inference":
				// infrastructure noise
			default:
				if len(tags) < 20 {
					tags = append(tags, t)
				}
			}
		}
		summary := "Hugging Face model"
		if m.PipelineTag != "" {
			summary = m.PipelineTag + " model"
		}
		if org, _, ok := strings.Cut(m.ID, "/"); ok {
			summary += " by " + org
		}
		it := model.Item{
			ID:          "hf:model/" + m.ID,
			Kind:        model.KindModel,
			Title:       m.ID,
			Summary:     summary + ".",
			URL:         "https://huggingface.co/" + m.ID,
			PublishedAt: parseTime(m.CreatedAt),
			Fields:      fieldsOf(model.FieldAI),
			Tags:        tags,
			License:     lic,
			Sources:     []model.SourceRef{{Source: "hf-models", Ref: m.ID, SeenAt: now}},
		}
		it.SetSignal("hf_likes", m.Likes)
		it.SetSignal("hf_downloads", m.Downloads)
		it.SetSignal("hf_trending", m.TrendingScore)
		out = append(out, it)
	}
	return out
}
