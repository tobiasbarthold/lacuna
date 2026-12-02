package feed

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// feedSpec is one RSS/Atom feed of a publication or lab.
type feedSpec struct {
	Name  string      // short id, used in tags and source refs
	URL   string      // feed URL
	Field model.Field // implied field ("" = classify by text, fallback Default)
}

// syndicationSource is a generic source over a list of RSS/Atom feeds.
type syndicationSource struct {
	env      Env
	name     string
	kind     model.Kind
	feeds    []feedSpec
	fallback model.Field
	tagPfx   string
	maxAge   time.Duration // ignore entries older than since minus this overlap
}

func (s *syndicationSource) Name() string { return s.name }

func (s *syndicationSource) Fields() []model.Field {
	var fs []model.Field
	for _, f := range s.feeds {
		if f.Field != "" {
			fs = append(fs, f.Field)
		}
	}
	return model.NormalizeFields(append(fs, s.fallback))
}

func (s *syndicationSource) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	now := s.env.now()
	cutoff := since.Add(-s.maxAge)
	var out []model.Item
	var errs []string
	ok := 0
	for _, f := range s.feeds {
		resp, err := s.env.HTTP.Get(ctx, f.URL, withTTL(time.Hour))
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", f.Name, err))
			continue
		}
		entries, err := parseSyndication(resp.Body)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", f.Name, err))
			continue
		}
		ok++
		out = append(out, s.toItems(f, entries, cutoff, now)...)
	}
	if ok == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("%s: %s", s.name, strings.Join(errs, "; "))
	}
	if len(errs) > 0 {
		return dedupeByID(out), &PartialError{Source: s.name, Errs: errs}
	}
	return dedupeByID(out), nil
}

func (s *syndicationSource) toItems(f feedSpec, entries []entry, cutoff, now time.Time) []model.Item {
	var out []model.Item
	for _, e := range entries {
		if e.Title == "" || e.Link == "" {
			continue
		}
		if e.Published.IsZero() || e.Published.Before(cutoff) {
			continue
		}
		summary := Truncate(StripHTML(firstNonEmpty(e.Summary, e.Content)), 600)
		if IsBio(e.Title) {
			continue
		}
		var fields []model.Field
		if f.Field != "" {
			fields = []model.Field{f.Field}
		} else {
			fields = Classify(e.Title+" "+summary, 1)
			if len(fields) == 0 && s.fallback != "" {
				fields = []model.Field{s.fallback}
			}
		}
		if len(fields) == 0 {
			continue
		}
		id := KeyForURL(e.Link)
		kind := s.kind
		if strings.HasPrefix(id, "arxiv:") {
			kind = model.KindPaper
		}
		tags := []string{s.tagPfx + f.Name}
		for _, c := range e.Categories {
			if len(tags) < 12 {
				tags = append(tags, strings.ToLower(c))
			}
		}
		it := model.Item{
			ID:          id,
			Kind:        kind,
			Title:       e.Title,
			Summary:     summary,
			URL:         e.Link,
			PublishedAt: e.Published,
			Fields:      fields,
			Tags:        tags,
			Authors:     e.Authors,
			License:     model.LicenseMetadataOnly,
			Sources:     []model.SourceRef{{Source: s.name, Ref: e.Link, SeenAt: now}},
		}
		if id != URLKey(e.Link) {
			it.Aliases = []string{URLKey(e.Link)}
		}
		out = append(out, it)
	}
	return out
}

// PartialError reports that some sub-feeds of a source failed while others worked.
type PartialError struct {
	Source string
	Errs   []string
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("%s: %d sub-feed(s) failed: %s", e.Source, len(e.Errs), strings.Join(e.Errs, "; "))
}

// NewQuanta returns Quanta Magazine's mathematics, physics and computer-science feeds.
func NewQuanta(env Env) Source {
	return &syndicationSource{env: env, name: "quanta", kind: model.KindArticle, fallback: model.FieldAI,
		tagPfx: "quanta-", maxAge: 24 * time.Hour, feeds: []feedSpec{
			{Name: "mathematics", URL: "https://www.quantamagazine.org/mathematics/feed/", Field: model.FieldMath},
			{Name: "physics", URL: "https://www.quantamagazine.org/physics/feed/", Field: model.FieldPhysics},
			{Name: "computer-science", URL: "https://www.quantamagazine.org/computer-science/feed/"},
		}}
}

// LabFeeds are the verified RSS/Atom feeds of major AI labs.
// Labs without a public feed (checked 2026-12): Anthropic, Meta AI, xAI, DeepSeek, Cohere.
var LabFeeds = []feedSpec{
	{Name: "openai", URL: "https://openai.com/news/rss.xml", Field: model.FieldAI},
	{Name: "google-deepmind", URL: "https://deepmind.google/blog/rss.xml", Field: model.FieldAI},
	{Name: "google-research", URL: "https://research.google/blog/rss/"},
	{Name: "microsoft-research", URL: "https://www.microsoft.com/en-us/research/feed/"},
	{Name: "mistral", URL: "https://mistral.ai/news/rss", Field: model.FieldAI},
	{Name: "huggingface", URL: "https://huggingface.co/blog/feed.xml", Field: model.FieldAI},
	{Name: "allen-ai", URL: "https://allenai.org/rss.xml", Field: model.FieldAI},
	{Name: "bair", URL: "https://bair.berkeley.edu/blog/feed.xml", Field: model.FieldAI},
	{Name: "apple-ml", URL: "https://machinelearning.apple.com/rss.xml", Field: model.FieldAI},
	{Name: "amazon-science", URL: "https://www.amazon.science/index.rss"},
	{Name: "nvidia-developer", URL: "https://developer.nvidia.com/blog/feed", Field: model.FieldAI},
	{Name: "qwen", URL: "https://qwenlm.github.io/blog/index.xml", Field: model.FieldAI},
}

// NewLabs returns the AI lab blogs source.
func NewLabs(env Env) Source {
	return &syndicationSource{env: env, name: "labs", kind: model.KindPost, fallback: model.FieldAI,
		tagPfx: "lab:", maxAge: 48 * time.Hour, feeds: LabFeeds}
}
