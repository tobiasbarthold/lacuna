package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// PaperQuestionsName is the source name of open questions extracted from papers.
const PaperQuestionsName = "paper-questions"

// Question is one open question stated in a paper.
type Question struct {
	Text string `json:"question"`
	Kind string `json:"kind"` // open-problem | conjecture | future-work | unknown | limitation
}

// QuestionExtractor finds open questions in a feed item (title + abstract today;
// full text can be passed in Summary later).
type QuestionExtractor interface {
	Name() string
	Extract(ctx context.Context, it model.Item) ([]Question, error)
}

// ---- deterministic heuristic ----

// HeuristicExtractor returns abstract sentences with explicit open-question cues
// ("open problem", "remains open", "we conjecture", "future work", "it is unknown whether" …).
type HeuristicExtractor struct {
	Max int // questions per paper (default 3)
}

func (HeuristicExtractor) Name() string { return "heuristic" }

var questionCues = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"open-problem", regexp.MustCompile(`(?i)\b(open (problems?|questions?|challenges?)|remains? (open|unresolved|elusive|a challenge|an open)|` +
		`outstanding (problems?|questions?)|long-standing (problem|question)|left open|still open|unsolved)\b`)},
	{"conjecture", regexp.MustCompile(`(?i)\b(we conjecture|is conjectured|conjecture that|we pose|we raise the question|we ask whether)\b`)},
	{"unknown", regexp.MustCompile(`(?i)\b((it|this) (is|remains) (still )?(unknown|unclear|not (yet )?(known|understood|clear))|` +
		`(little|not much) is known|poorly understood|has (not )?yet to be|have yet to be|is an open)\b`)},
	{"future-work", regexp.MustCompile(`(?i)\b(future (work|research|directions?|studies)|left (for|to) future|we leave .{0,40} (for|to) future)\b`)},
	{"limitation", regexp.MustCompile(`(?i)\b(a (key|major|fundamental) limitation|limitations? (of|remain)|fails? to (capture|explain|generalize))\b`)},
}

var reSentenceEnd = regexp.MustCompile(`[.!?]["')\]]?\s+`)

// splitSentences splits prose at sentence ends followed by an upper-case letter, digit or
// "$" (keeps "e.g. x", "et al. 2020" mostly together).
func splitSentences(s string) []string {
	var out []string
	start := 0
	for _, m := range reSentenceEnd.FindAllStringIndex(s, -1) {
		if m[1] >= len(s) {
			break
		}
		c := s[m[1]]
		if !(c >= 'A' && c <= 'Z' || c == '$' || c == '(' || c >= '0' && c <= '9') {
			continue
		}
		prev := strings.ToLower(s[max(start, m[0]-5):m[0]])
		if strings.HasSuffix(prev, "e.g") || strings.HasSuffix(prev, "i.e") || strings.HasSuffix(prev, "et al") ||
			strings.HasSuffix(prev, "fig") || strings.HasSuffix(prev, "eq") || strings.HasSuffix(prev, "cf") {
			continue
		}
		out = append(out, strings.TrimSpace(s[start:m[1]]))
		start = m[1]
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, rest)
	}
	return out
}

// Extract implements QuestionExtractor.
func (h HeuristicExtractor) Extract(_ context.Context, it model.Item) ([]Question, error) {
	max := h.Max
	if max <= 0 {
		max = 3
	}
	var out []Question
	for _, sent := range splitSentences(feed.CleanText(it.Summary)) {
		n := len([]rune(sent))
		if n < 40 || n > 600 {
			continue
		}
		for _, c := range questionCues {
			if c.re.MatchString(sent) {
				out = append(out, Question{Text: sent, Kind: c.kind})
				break
			}
		}
		if len(out) == max {
			break
		}
	}
	return out, nil
}

// ---- LLM hook ----

// LLM is the text-completion capability the LLM-backed extractor needs. Backends live in
// internal/llm (Ollama, OpenAI-compatible, opencode CLI); a thin adapter satisfying this
// interface plugs one in (see cmd/lacuna: catalogLLM).
type LLM interface {
	Complete(ctx context.Context, prompt string) (string, error)
}

// LLMExtractor asks an LLM for the open questions of a paper and expects a JSON array
// [{"question": "...", "kind": "..."}]. Only questions that are stated in the text count.
type LLMExtractor struct {
	LLM LLM
	Max int // questions per paper (default 3)
}

func (LLMExtractor) Name() string { return "llm" }

// QuestionPrompt is the prompt sent to the LLM for one paper.
func QuestionPrompt(it model.Item, max int) string {
	return fmt.Sprintf(`You extract open research questions from a paper's title and abstract.
Return ONLY a JSON array (no prose) of at most %d objects {"question": "...", "kind": "..."} where kind is one of
open-problem, conjecture, future-work, unknown, limitation. Each question must be stated or clearly implied by the
text (limitations, future work, open problems); phrase it as a self-contained question. Return [] if there is none.

Title: %s
Abstract: %s
`, max, feed.CleanText(it.Title), feed.CleanText(it.Summary))
}

var reJSONArray = regexp.MustCompile(`(?s)\[.*\]`)

// Extract implements QuestionExtractor.
func (l LLMExtractor) Extract(ctx context.Context, it model.Item) ([]Question, error) {
	if l.LLM == nil {
		return nil, errors.New("llm extractor: no LLM backend configured")
	}
	max := l.Max
	if max <= 0 {
		max = 3
	}
	resp, err := l.LLM.Complete(ctx, QuestionPrompt(it, max))
	if err != nil {
		return nil, err
	}
	raw := reJSONArray.FindString(resp)
	if raw == "" {
		return nil, fmt.Errorf("llm extractor: no JSON array in response %q", feed.Truncate(resp, 80))
	}
	var qs []Question
	if err := json.Unmarshal([]byte(raw), &qs); err != nil {
		return nil, fmt.Errorf("llm extractor: %w", err)
	}
	var out []Question
	for _, q := range qs {
		q.Text = strings.TrimSpace(q.Text)
		if len([]rune(q.Text)) < 15 {
			continue
		}
		if q.Kind == "" {
			q.Kind = "open-problem"
		}
		out = append(out, q)
		if len(out) == max {
			break
		}
	}
	return out, nil
}

// FallbackExtractor uses Primary and falls back to Fallback when Primary fails.
type FallbackExtractor struct {
	Primary, Fallback QuestionExtractor
}

func (f FallbackExtractor) Name() string { return f.Primary.Name() + "+" + f.Fallback.Name() }

// Extract implements QuestionExtractor.
func (f FallbackExtractor) Extract(ctx context.Context, it model.Item) ([]Question, error) {
	qs, err := f.Primary.Extract(ctx, it)
	if err == nil {
		return qs, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return f.Fallback.Extract(ctx, it)
}

// ---- source ----

// PaperQuestions turns feed papers (AI and physics) into open-question records
// paper:<arxiv id>#q<n>. It is incremental: Items returns the papers to process.
type PaperQuestions struct {
	Items     func(ctx context.Context) ([]model.Item, error)
	Extractor QuestionExtractor
}

// NewPaperQuestions returns the source; extractor nil means HeuristicExtractor.
func NewPaperQuestions(items func(ctx context.Context) ([]model.Item, error), ex QuestionExtractor) *PaperQuestions {
	if ex == nil {
		ex = HeuristicExtractor{}
	}
	return &PaperQuestions{Items: items, Extractor: ex}
}

func (s *PaperQuestions) Name() string   { return PaperQuestionsName }
func (s *PaperQuestions) Snapshot() bool { return false }

// Fetch extracts questions from every eligible paper.
func (s *PaperQuestions) Fetch(ctx context.Context) ([]model.Problem, error) {
	if s.Items == nil {
		return nil, nil
	}
	items, err := s.Items(ctx)
	if err != nil {
		return nil, err
	}
	var out []model.Problem
	var errs []error
	for _, it := range items {
		if !eligiblePaper(it) {
			continue
		}
		qs, err := s.Extractor.Extract(ctx, it)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			errs = append(errs, fmt.Errorf("%s: %w", it.ID, err))
			continue
		}
		out = append(out, PaperQuestionRecords(it, qs, s.Extractor.Name())...)
	}
	if len(errs) > 0 {
		if len(out) == 0 && len(errs) == len(items) {
			return nil, errors.Join(errs[:min(3, len(errs))]...)
		}
		return out, &PartialError{Source: s.Name(), Errs: errs}
	}
	return out, nil
}

// eligiblePaper: arXiv papers in AI or physics (open questions from mathematics papers
// come from the curated catalogs).
func eligiblePaper(it model.Item) bool {
	if it.Kind != model.KindPaper || !strings.HasPrefix(it.ID, "arxiv:") {
		return false
	}
	return it.HasField(model.FieldAI) || it.HasField(model.FieldPhysics)
}

// PaperQuestionRecords converts extracted questions into problem records.
func PaperQuestionRecords(it model.Item, qs []Question, extractor string) []model.Problem {
	arxivID := strings.TrimPrefix(it.ID, "arxiv:")
	var fields []model.Field
	for _, f := range it.Fields {
		if f == model.FieldAI || f == model.FieldPhysics {
			fields = append(fields, f)
		}
	}
	title := feed.CleanText(it.Title)
	out := make([]model.Problem, 0, len(qs))
	for i, q := range qs {
		p := model.Problem{
			ID:        fmt.Sprintf("paper:%s#q%d", arxivID, i+1),
			Title:     feed.Truncate(q.Text, 160),
			Statement: q.Text,
			Fields:    model.NormalizeFields(fields),
			Tags:      append([]string{q.Kind}, it.Tags...),
			Status:    model.StatusOpen,
			Source:    PaperQuestionsName,
			SourceURL: "https://arxiv.org/abs/" + arxivID,
			License:   model.LicenseCC0,
			Attribution: fmt.Sprintf("From the abstract of arXiv:%s %q (arXiv metadata, CC0 1.0); extracted by Lacuna (%s)",
				arxivID, feed.Truncate(title, 120), extractor),
		}
		p.SetMeta("paper_id", it.ID)
		p.SetMeta("paper_title", title)
		p.SetMeta("question_kind", q.Kind)
		p.SetMeta("extractor", extractor)
		if !it.PublishedAt.IsZero() {
			p.SetMeta("paper_published", it.PublishedAt.Format("2006-01-02"))
		}
		out = append(out, p)
	}
	return out
}
