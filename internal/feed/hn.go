package feed

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// HN reads Hacker News stories via the Algolia API and keeps those about AI,
// mathematics or physics (keywords, or links to arXiv / Hugging Face / OpenReview).
type HN struct {
	env       Env
	Base      string // default https://hn.algolia.com/api/v1
	MinPoints int
	MaxPages  int
}

// NewHN returns the Hacker News source.
func NewHN(env Env) *HN {
	return &HN{env: env, Base: "https://hn.algolia.com/api/v1", MinPoints: 10, MaxPages: 5}
}

func (h *HN) Name() string          { return "hn" }
func (h *HN) Fields() []model.Field { return model.AllFields }

type hnHit struct {
	ObjectID    string  `json:"objectID"`
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Points      float64 `json:"points"`
	NumComments float64 `json:"num_comments"`
	CreatedAtI  int64   `json:"created_at_i"`
	StoryText   string  `json:"story_text"`
	Author      string  `json:"author"`
}

type hnResponse struct {
	Hits    []hnHit `json:"hits"`
	NbPages int     `json:"nbPages"`
	Page    int     `json:"page"`
}

func (h *HN) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	now := h.env.now()
	// Re-read the last two days so points/comments of recent stories get refreshed.
	from := since
	if refresh := now.Add(-48 * time.Hour); from.IsZero() || from.After(refresh) {
		from = refresh
	}
	if floor := now.AddDate(0, 0, -7); from.Before(floor) {
		from = floor
	}
	var out []model.Item
	for page := 0; page < h.MaxPages; page++ {
		q := url.Values{}
		q.Set("tags", "story")
		q.Set("numericFilters", fmt.Sprintf("created_at_i>%d,points>=%d", from.Unix(), h.MinPoints))
		q.Set("hitsPerPage", "1000")
		q.Set("page", fmt.Sprint(page))
		var r hnResponse
		if err := getJSON(ctx, h.env, h.Base+"/search_by_date?"+q.Encode(), &r, withTTL(20*time.Minute)); err != nil {
			if page == 0 {
				return nil, fmt.Errorf("hn: %w", err)
			}
			break
		}
		out = append(out, hnToItems(r.Hits, now)...)
		if page+1 >= r.NbPages {
			break
		}
	}
	return dedupeByID(out), nil
}

// researchHosts are link targets that make an HN story relevant by themselves.
var researchHosts = map[string]model.Field{
	"arxiv.org": "", "huggingface.co": model.FieldAI, "openreview.net": model.FieldAI,
	"alphaxiv.org": "", "paperswithcode.com": model.FieldAI, "mathoverflow.net": model.FieldMath,
	"inspirehep.net": model.FieldPhysics, "terrytao.wordpress.com": model.FieldMath,
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func hnToItems(hits []hnHit, now time.Time) []model.Item {
	var out []model.Item
	for _, hit := range hits {
		title := CleanText(hit.Title)
		if title == "" || hit.ObjectID == "" || IsBio(title) {
			continue
		}
		link := strings.TrimSpace(hit.URL)
		discussion := "https://news.ycombinator.com/item?id=" + hit.ObjectID
		if link == "" {
			link = discussion
		}
		host := hostOf(link)
		fields := Classify(title, 1)
		hostField, research := researchHosts[host]
		if hostField != "" {
			fields = model.NormalizeFields(append(fields, hostField))
		}
		id := KeyForURL(link)
		// Without a field only arXiv papers are kept: they get their fields when merged with the arXiv entry.
		// Other research-host links (arXiv listings, alphaxiv pages …) that no keyword classifies are dropped.
		if len(fields) == 0 && (!research || !strings.HasPrefix(id, "arxiv:")) {
			continue
		}
		kind := model.KindPost
		switch {
		case strings.HasPrefix(id, "arxiv:"):
			kind = model.KindPaper
		case strings.HasPrefix(id, "gh:"):
			kind = model.KindRepo
		case strings.HasPrefix(id, "hf:model/"):
			kind = model.KindModel
		}
		it := model.Item{
			ID:          id,
			Kind:        kind,
			Title:       title,
			Summary:     Truncate(StripHTML(hit.StoryText), 600),
			URL:         link,
			PublishedAt: time.Unix(hit.CreatedAtI, 0).UTC(),
			Fields:      fields,
			Tags:        []string{"hn"},
			License:     model.LicenseMetadataOnly,
			Sources:     []model.SourceRef{{Source: "hn", Ref: hit.ObjectID, SeenAt: now}},
		}
		if id != URLKey(link) {
			it.Aliases = []string{URLKey(link)}
		}
		it.SetSignal("hn_points", hit.Points)
		it.SetSignal("hn_comments", hit.NumComments)
		out = append(out, it)
	}
	return out
}
