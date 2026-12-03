// Package paperq extracts open research questions from new AI and physics papers with an
// LLM (internal/llm) and turns them into catalog problems paper:<arxiv id>#q<n>.
//
// Per run, at most MaxLLM papers (newest first) go through the LLM within Budget; for each,
// the arXiv HTML rendering (arxiv.org/html/<id>, robots.txt allows /html, Crawl-delay 15 s)
// is fetched through internal/httpx and its limitations / future work / open questions /
// outlook / discussion / conclusion sections are added to the abstract. HTML fetching runs
// ahead of the LLM, so the crawl delay overlaps with generation. All other papers, and every
// paper whose LLM call fails, fall back to the deterministic abstract heuristic
// (catalog.HeuristicExtractor). Questions are paraphrases; the only verbatim text kept is a
// short evidence quote (≤ 25 words, MaxEvidenceWords) that must occur in the source text. Records carry the
// paper's arXiv license and an attribution. Questions that duplicate each other or an
// existing catalog problem are dropped (Dedupe).
package paperq

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/catalog"
	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Options configure the source.
type Options struct {
	LLM          llm.Backend   // nil: heuristic only
	HTTP         *httpx.Client // nil: abstracts only (no arXiv HTML)
	MaxLLM       int           // papers per run through the LLM (default 40)
	Budget       time.Duration // wall-clock budget for the LLM part (default 20 min)
	MaxQuestions int           // per paper (default 3)
	MaxChars     int           // full-text characters sent to the LLM (default 6000)
	// Existing returns texts of problems already in the catalog (titles), for dedupe.
	Existing func(ctx context.Context) ([]string, error)
	Logf     func(format string, args ...any)
	Now      func() time.Time
}

// Stats of the last Fetch.
type Stats struct {
	Papers      int           `json:"papers"`       // eligible papers
	LLMPapers   int           `json:"llm_papers"`   // papers answered by the LLM
	LLMFailed   int           `json:"llm_failed"`   // LLM errors (heuristic used)
	HTMLPapers  int           `json:"html_papers"`  // papers with arXiv HTML sections
	Heuristic   int           `json:"heuristic"`    // papers handled by the heuristic only
	Questions   int           `json:"questions"`    // records returned
	Duplicates  int           `json:"duplicates"`   // questions dropped as duplicates
	Ungrounded  int           `json:"ungrounded"`   // questions dropped: evidence not in the text
	LLMDuration time.Duration `json:"llm_duration"` // wall time of the LLM part
}

// Source implements catalog.Source ("paper-questions", incremental).
type Source struct {
	Items func(ctx context.Context) ([]model.Item, error)
	Opt   Options
	Stats Stats
}

// New returns the source; items is usually catalog.StorePapers(st, now).
func New(items func(ctx context.Context) ([]model.Item, error), opt Options) *Source {
	if opt.MaxLLM <= 0 {
		opt.MaxLLM = 40
	}
	if opt.Budget <= 0 {
		opt.Budget = 20 * time.Minute
	}
	if opt.MaxQuestions <= 0 {
		opt.MaxQuestions = 3
	}
	if opt.MaxChars <= 0 {
		opt.MaxChars = 6000
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Source{Items: items, Opt: opt}
}

// Name implements catalog.Source.
func (s *Source) Name() string { return catalog.PaperQuestionsName }

// Snapshot implements catalog.Source (incremental: records are upserted).
func (s *Source) Snapshot() bool { return false }

func eligible(it model.Item) bool {
	if it.Kind != model.KindPaper || !strings.HasPrefix(it.ID, "arxiv:") {
		return false
	}
	return it.HasField(model.FieldAI) || it.HasField(model.FieldPhysics)
}

type fetched struct {
	it  model.Item
	ft  FullText
	err error
}

// Fetch implements catalog.Source.
func (s *Source) Fetch(ctx context.Context) ([]model.Problem, error) {
	s.Stats = Stats{}
	if s.Items == nil {
		return nil, nil
	}
	items, err := s.Items(ctx)
	if err != nil {
		return nil, err
	}
	var papers []model.Item
	for _, it := range items {
		if eligible(it) {
			papers = append(papers, it)
		}
	}
	s.Stats.Papers = len(papers)
	nLLM := 0
	if s.Opt.LLM != nil {
		if err := llm.UntrustedInputOK(s.Opt.LLM); err != nil {
			return nil, err // paper text is untrusted: never hand it to an agent CLI
		}
		nLLM = min(s.Opt.MaxLLM, len(papers))
	}
	var out []model.Problem
	heur := catalog.HeuristicExtractor{Max: s.Opt.MaxQuestions}
	heuristic := func(it model.Item) {
		qs, _ := heur.Extract(ctx, it)
		out = append(out, catalog.PaperQuestionRecords(it, qs, heur.Name())...)
		s.Stats.Heuristic++
	}

	if nLLM > 0 {
		llmStart := time.Now()
		lctx, cancel := context.WithTimeout(ctx, s.Opt.Budget)
		ch := make(chan fetched, 4)
		go func() { // HTML ahead of the LLM (crawl delay overlaps with generation)
			defer close(ch)
			for _, it := range papers[:nLLM] {
				f := fetched{it: it}
				if s.Opt.HTTP != nil {
					f.ft, f.err = FetchFullText(lctx, s.Opt.HTTP, strings.TrimPrefix(it.ID, "arxiv:"), s.Opt.MaxChars)
				}
				select {
				case ch <- f:
				case <-lctx.Done():
					return
				}
			}
		}()
		done := map[string]bool{}
		for f := range ch {
			if lctx.Err() != nil {
				break
			}
			if f.err != nil && !errors.Is(f.err, ErrNoHTML) {
				s.Opt.Logf("paper-questions: %s: html: %v", f.it.ID, f.err)
			}
			if len(f.ft.Sections) > 0 {
				s.Stats.HTMLPapers++
			}
			recs, stats, err := s.extractLLM(lctx, f.it, f.ft)
			s.Stats.Ungrounded += stats
			if err != nil {
				if lctx.Err() != nil {
					break
				}
				s.Stats.LLMFailed++
				s.Opt.Logf("paper-questions: %s: llm: %v (heuristic used)", f.it.ID, err)
				continue // heuristic below
			}
			done[f.it.ID] = true
			s.Stats.LLMPapers++
			out = append(out, recs...)
		}
		cancel()
		for range ch { // drain the fetcher
		}
		s.Stats.LLMDuration = time.Since(llmStart)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for _, it := range papers {
			if !done[it.ID] {
				heuristic(it)
			}
		}
	} else {
		for _, it := range papers {
			heuristic(it)
		}
	}

	var existing []string
	if s.Opt.Existing != nil {
		if existing, err = s.Opt.Existing(ctx); err != nil {
			return nil, err
		}
	}
	before := len(out)
	out = Dedupe(out, existing)
	s.Stats.Duplicates = before - len(out)
	s.Stats.Questions = len(out)
	s.Opt.Logf("paper-questions: %d papers (%d LLM, %d LLM failed, %d with HTML sections, %d heuristic) -> %d questions (%d duplicates, %d ungrounded dropped) in %v",
		s.Stats.Papers, s.Stats.LLMPapers, s.Stats.LLMFailed, s.Stats.HTMLPapers, s.Stats.Heuristic, s.Stats.Questions,
		s.Stats.Duplicates, s.Stats.Ungrounded, s.Stats.LLMDuration.Round(time.Second))
	return out, nil
}

// ---- LLM extraction ----

// System is the system prompt of question extraction.
const System = `You extract open research questions from scientific papers. You only report questions the authors themselves state or clearly imply as open (limitations, future work, open problems, conjectures). You never invent questions.`

// Prompt builds the extraction prompt for one paper.
func Prompt(it model.Item, ft FullText, max int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Title: %s\n\nAbstract: %s\n", feed.CleanText(it.Title), feed.CleanText(it.Summary))
	for _, s := range ft.Sections {
		fmt.Fprintf(&b, "\nSection \"%s\": %s\n", s.Title, s.Text)
	}
	fmt.Fprintf(&b, `
List at most %d concrete open research questions that this paper states or clearly implies are still open.
Rules:
- Each question is one self-contained sentence ending with "?", understandable without the paper
  (name the system, model or quantity; no "this", "our method", "the proposed approach").
- It must be a research question others could work on, not a summary of the paper's results and not a
  generic wish ("more experiments are needed").
- "evidence" is a short exact quote (at most 25 words) from the text above that shows the question is open.
- "kind" is one of: open-problem, conjecture, future-work, limitation, unknown.
- If the text states no open question, return an empty list.
Answer as JSON: {"questions": [{"question": "...", "kind": "...", "evidence": "..."}]}`, max)
	return b.String()
}

var questionsSchema = []byte(`{"type":"object","properties":{"questions":{"type":"array","maxItems":5,"items":{"type":"object","properties":{"question":{"type":"string"},"kind":{"type":"string","enum":["open-problem","conjecture","future-work","limitation","unknown"]},"evidence":{"type":"string"}},"required":["question","kind","evidence"]}}},"required":["questions"]}`)

type llmQuestion struct {
	Question string `json:"question"`
	Kind     string `json:"kind"`
	Evidence string `json:"evidence"`
}

var validKinds = map[string]bool{"open-problem": true, "conjecture": true, "future-work": true, "limitation": true, "unknown": true}

// extractLLM returns the records for one paper and the number of ungrounded questions dropped.
func (s *Source) extractLLM(ctx context.Context, it model.Item, ft FullText) ([]model.Problem, int, error) {
	var resp struct {
		Questions []llmQuestion `json:"questions"`
	}
	req := llm.Request{System: System, Prompt: Prompt(it, ft, s.Opt.MaxQuestions), MaxTokens: 700, Schema: questionsSchema}
	if err := llm.CompleteJSON(ctx, s.Opt.LLM, req, &resp); err != nil {
		return nil, 0, err
	}
	source := strings.ToLower(feed.CleanText(it.Title) + " " + feed.CleanText(it.Summary))
	for _, sec := range ft.Sections {
		source += " " + strings.ToLower(sec.Text)
	}
	var qs []llmQuestion
	ungrounded := 0
	for _, q := range resp.Questions {
		q.Question = strings.Join(strings.Fields(fixTeX(q.Question)), " ")
		q.Evidence = strings.Trim(strings.Join(strings.Fields(q.Evidence), " "), `"“”'`)
		n := len([]rune(q.Question))
		if n < 25 || n > 400 || !strings.Contains(q.Question, "?") {
			continue
		}
		if !Grounded(q.Evidence, source) {
			ungrounded++
			continue
		}
		if !validKinds[q.Kind] {
			q.Kind = "open-problem"
		}
		// Short citation only (DATA_SOURCES.md): never ship more than MaxEvidenceWords words of a paper.
		if w := strings.Fields(q.Evidence); len(w) > MaxEvidenceWords {
			q.Evidence = strings.Join(w[:MaxEvidenceWords], " ") + " …"
		}
		qs = append(qs, q)
		if len(qs) == s.Opt.MaxQuestions {
			break
		}
	}
	return Records(it, qs, ft, s.Opt.LLM.Name()), ungrounded, nil
}

// fixTeX undoes JSON escapes that small models produce from TeX written with single
// backslashes ("$\\bar{\\nu}$" decodes to a backspace and a newline).
// Tab, CR and LF only count when a common TeX command follows (\nu, \tau, \rho, …).
func fixTeX(s string) string {
	s = strings.NewReplacer("\b", `\b`, "\f", `\f`).Replace(s)
	return reCtlTeX.ReplaceAllStringFunc(s, func(m string) string {
		return map[byte]string{'\t': `\t`, '\r': `\r`, '\n': `\n`}[m[0]] + m[1:]
	})
}

var reCtlTeX = regexp.MustCompile("(\n(?:u|abla|eq|ot|i|ewline)|\t(?:au|heta|imes|o|ilde|ext|extbf|frac)|\r(?:ho|ight|angle|m))([^a-zA-Z]|$)")

// MaxEvidenceWords caps the evidence quote stored from a paper (short citation, see DATA_SOURCES.md).
const MaxEvidenceWords = 25

// Grounded reports whether at least 70 % of the evidence quote's words (≥ 4 words) occur in
// the source text: a cheap guard against invented questions.
func Grounded(evidence, sourceLower string) bool {
	words := wordsOf(evidence)
	if len(words) < 4 {
		return false
	}
	src := map[string]bool{}
	for _, w := range wordsOf(sourceLower) {
		src[w] = true
	}
	hit := 0
	for _, w := range words {
		if src[w] {
			hit++
		}
	}
	return float64(hit) >= 0.7*float64(len(words))
}

// Records builds the problem records of LLM-extracted questions.
func Records(it model.Item, qs []llmQuestion, ft FullText, extractor string) []model.Problem {
	arxivID := strings.TrimPrefix(it.ID, "arxiv:")
	var fields []model.Field
	for _, f := range it.Fields {
		if f == model.FieldAI || f == model.FieldPhysics {
			fields = append(fields, f)
		}
	}
	title := feed.CleanText(it.Title)
	lic := ft.License
	licText := ft.Raw
	if lic == model.LicenseUnknown {
		lic, licText = model.LicenseArxivNonExcl, "arXiv.org perpetual non-exclusive license (assumed: no HTML license line)"
	}
	from := "abstract"
	if len(ft.Sections) > 0 {
		var names []string
		for _, s := range ft.Sections {
			names = append(names, s.Title)
		}
		from = "abstract and sections " + strings.Join(names, ", ")
	}
	out := make([]model.Problem, 0, len(qs))
	for i, q := range qs {
		p := model.Problem{
			ID:        fmt.Sprintf("paper:%s#q%d", arxivID, i+1),
			Title:     feed.Truncate(q.Question, 160),
			Statement: q.Question,
			Fields:    model.NormalizeFields(fields),
			Tags:      append([]string{q.Kind}, it.Tags...),
			Status:    model.StatusOpen,
			Source:    catalog.PaperQuestionsName,
			SourceURL: "https://arxiv.org/abs/" + arxivID,
			License:   lic,
			Attribution: fmt.Sprintf("Open question paraphrased by Lacuna (%s) from arXiv:%s %q by its authors (%s); the evidence quote is a short citation",
				extractor, arxivID, feed.Truncate(title, 120), licText),
		}
		p.SetMeta("paper_id", it.ID)
		p.SetMeta("paper_title", title)
		p.SetMeta("question_kind", q.Kind)
		p.SetMeta("extractor", extractor)
		p.SetMeta("evidence", feed.Truncate(q.Evidence, 240))
		p.SetMeta("extracted_from", from)
		p.SetMeta("paper_license", string(lic))
		if !it.PublishedAt.IsZero() {
			p.SetMeta("paper_published", it.PublishedAt.Format("2006-01-02"))
		}
		out = append(out, p)
	}
	return out
}
