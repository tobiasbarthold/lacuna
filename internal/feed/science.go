package feed

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

// ---- MathOverflow (StackExchange API, keyless) ----

// MathOverflow reads new and hot questions from mathoverflow.net via the StackExchange API.
type MathOverflow struct {
	env  Env
	Base string // default https://api.stackexchange.com/2.3
}

// NewMathOverflow returns the MathOverflow source.
func NewMathOverflow(env Env) *MathOverflow {
	return &MathOverflow{env: env, Base: "https://api.stackexchange.com/2.3"}
}

func (m *MathOverflow) Name() string          { return "mathoverflow" }
func (m *MathOverflow) Fields() []model.Field { return fieldsOf(model.FieldMath, model.FieldPhysics) }

type seQuestion struct {
	QuestionID   int64    `json:"question_id"`
	Title        string   `json:"title"`
	Link         string   `json:"link"`
	Body         string   `json:"body"`
	Score        float64  `json:"score"`
	ViewCount    float64  `json:"view_count"`
	AnswerCount  float64  `json:"answer_count"`
	Tags         []string `json:"tags"`
	CreationDate int64    `json:"creation_date"`
	IsAnswered   bool     `json:"is_answered"`
	Owner        struct {
		DisplayName string `json:"display_name"`
	} `json:"owner"`
}

type seResponse struct {
	Items          []seQuestion `json:"items"`
	HasMore        bool         `json:"has_more"`
	Backoff        int          `json:"backoff"`
	QuotaRemaining int          `json:"quota_remaining"`
	ErrorID        int          `json:"error_id"`
	ErrorMessage   string       `json:"error_message"`
}

func (m *MathOverflow) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	now := m.env.now()
	from := since
	if floor := now.AddDate(0, 0, -7); from.IsZero() || from.Before(floor) {
		from = floor
	}
	reqs := []url.Values{}
	newQ := url.Values{"site": {"mathoverflow"}, "sort": {"creation"}, "order": {"desc"}, "pagesize": {"100"},
		"fromdate": {strconv.FormatInt(from.Unix(), 10)}, "filter": {"withbody"}}
	hotQ := url.Values{"site": {"mathoverflow"}, "sort": {"hot"}, "order": {"desc"}, "pagesize": {"50"}, "filter": {"withbody"}}
	reqs = append(reqs, newQ, hotQ)
	var out []model.Item
	for i, q := range reqs {
		var r seResponse
		err := getJSON(ctx, m.env, m.Base+"/questions?"+q.Encode(), &r, withTTL(30*time.Minute))
		if r.Backoff > 0 { // API asks clients to pause before hitting the same method again
			m.env.HTTP.Penalize(hostOf(m.Base), time.Duration(r.Backoff)*time.Second)
		}
		if err != nil {
			if i == 0 {
				return nil, fmt.Errorf("mathoverflow: %w", err)
			}
			break
		}
		if r.ErrorID != 0 {
			return nil, fmt.Errorf("mathoverflow: API error %d: %s", r.ErrorID, r.ErrorMessage)
		}
		out = append(out, seToItems(r.Items, now)...)
	}
	return dedupeByID(out), nil
}

func seToItems(qs []seQuestion, now time.Time) []model.Item {
	var out []model.Item
	for _, q := range qs {
		if q.QuestionID == 0 || q.Title == "" {
			continue
		}
		fields := []model.Field{model.FieldMath}
		for _, t := range q.Tags {
			if strings.HasPrefix(t, "mp.") || strings.Contains(t, "physics") || strings.HasPrefix(t, "quantum") {
				fields = append(fields, model.FieldPhysics)
			}
		}
		title := CleanText(q.Title)
		if IsBio(title) {
			continue
		}
		it := model.Item{
			ID:          fmt.Sprintf("mo:%d", q.QuestionID),
			Kind:        model.KindQuestion,
			Title:       title,
			Summary:     Truncate(StripHTML(q.Body), 600),
			URL:         q.Link,
			PublishedAt: time.Unix(q.CreationDate, 0).UTC(),
			Fields:      model.NormalizeFields(fields),
			Tags:        append([]string{}, q.Tags...),
			License:     model.LicenseStackExchange,
			Sources:     []model.SourceRef{{Source: "mathoverflow", Ref: strconv.FormatInt(q.QuestionID, 10), SeenAt: now}},
		}
		if q.Owner.DisplayName != "" {
			it.Authors = []string{CleanText(q.Owner.DisplayName)}
		}
		if q.Link != "" {
			it.Aliases = []string{URLKey(q.Link)}
		}
		it.SetSignal("mo_score", q.Score)
		it.SetSignal("mo_views", q.ViewCount)
		it.SetSignal("mo_answers", q.AnswerCount)
		out = append(out, it)
	}
	return out
}

// ---- INSPIRE-HEP ----

// Inspire reads new hep-th / gr-qc papers with citation counts from the INSPIRE-HEP
// literature API, plus the most-cited papers of the last two months (signal refresh).
type Inspire struct {
	env  Env
	Base string // default https://inspirehep.net/api
}

// NewInspire returns the INSPIRE-HEP source.
func NewInspire(env Env) *Inspire { return &Inspire{env: env, Base: "https://inspirehep.net/api"} }

func (s *Inspire) Name() string          { return "inspire" }
func (s *Inspire) Fields() []model.Field { return fieldsOf(model.FieldPhysics, model.FieldMath) }

type inspireResponse struct {
	Hits struct {
		Total int `json:"total"`
		Hits  []struct {
			ID       string `json:"id"`
			Metadata struct {
				ControlNumber int64   `json:"control_number"`
				CitationCount float64 `json:"citation_count"`
				Titles        []struct {
					Title string `json:"title"`
				} `json:"titles"`
				Abstracts []struct {
					Value  string `json:"value"`
					Source string `json:"source"`
				} `json:"abstracts"`
				ArxivEprints []struct {
					Value      string   `json:"value"`
					Categories []string `json:"categories"`
				} `json:"arxiv_eprints"`
				DOIs []struct {
					Value string `json:"value"`
				} `json:"dois"`
				EarliestDate string `json:"earliest_date"`
				Authors      []struct {
					FullName string `json:"full_name"`
				} `json:"authors"`
			} `json:"metadata"`
		} `json:"hits"`
	} `json:"hits"`
}

const inspireFields = "titles,abstracts,arxiv_eprints,citation_count,control_number,dois,earliest_date,authors.full_name"

func (s *Inspire) Fetch(ctx context.Context, since time.Time) ([]model.Item, error) {
	now := s.env.now()
	from := since
	if floor := now.AddDate(0, 0, -14); from.IsZero() || from.Before(floor) {
		from = floor
	}
	base := "(primarch:hep-th or primarch:gr-qc)"
	queries := []url.Values{
		{"q": {base + " and de >= " + from.Format("2006-01-02")}, "sort": {"mostrecent"}, "size": {"250"}, "fields": {inspireFields}},
		{"q": {base + " and de >= " + now.AddDate(0, 0, -60).Format("2006-01-02")}, "sort": {"mostcited"}, "size": {"50"}, "fields": {inspireFields}},
	}
	var out []model.Item
	for i, q := range queries {
		var r inspireResponse
		if err := getJSON(ctx, s.env, s.Base+"/literature?"+q.Encode(), &r, withTTL(time.Hour)); err != nil {
			if i == 0 {
				return nil, fmt.Errorf("inspire: %w", err)
			}
			break
		}
		out = append(out, inspireToItems(r, now)...)
	}
	return dedupeByID(out), nil
}

func inspireToItems(r inspireResponse, now time.Time) []model.Item {
	var out []model.Item
	for _, h := range r.Hits.Hits {
		md := h.Metadata
		if len(md.Titles) == 0 || md.ControlNumber == 0 {
			continue
		}
		recid := strconv.FormatInt(md.ControlNumber, 10)
		it := model.Item{
			ID:          "inspire:" + recid,
			Kind:        model.KindPaper,
			Title:       CleanText(md.Titles[0].Title),
			URL:         "https://inspirehep.net/literature/" + recid,
			PublishedAt: parseTime(md.EarliestDate),
			Fields:      []model.Field{model.FieldPhysics},
			Tags:        []string{"inspire"},
			License:     model.LicenseCC0, // INSPIRE metadata is CC0
			Sources:     []model.SourceRef{{Source: "inspire", Ref: recid, SeenAt: now}},
			Aliases:     []string{URLKey("https://inspirehep.net/literature/" + recid)},
		}
		if IsBio(it.Title) {
			continue
		}
		for _, a := range md.Abstracts {
			if len(a.Value) > len(it.Summary) {
				it.Summary = CleanText(a.Value)
			}
		}
		if len(md.ArxivEprints) > 0 {
			if id, ok := ArxivIDFromString(md.ArxivEprints[0].Value); ok {
				it.Aliases = append(it.Aliases, it.ID)
				it.ID = "arxiv:" + id
				it.URL = "https://arxiv.org/abs/" + id
				it.Fields = model.NormalizeFields(append(it.Fields, ArxivItemFields(md.ArxivEprints[0].Categories)...))
				it.Tags = append(it.Tags, md.ArxivEprints[0].Categories...)
			}
		}
		for _, d := range md.DOIs {
			if d.Value != "" {
				it.Aliases = append(it.Aliases, "doi:"+strings.ToLower(d.Value))
			}
		}
		for i, a := range md.Authors {
			if i >= 50 {
				break
			}
			it.Authors = append(it.Authors, a.FullName)
		}
		it.SetSignal("citations", md.CitationCount)
		out = append(out, it)
	}
	return out
}
