package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// CrawlOptions configures Crawl.
type CrawlOptions struct {
	Concurrency int              // sources fetched in parallel (default 6: they use different hosts)
	Now         func() time.Time // default time.Now
	Logf        func(format string, args ...any)
}

// SourceResult is the outcome of one catalog source in a crawl.
type SourceResult struct {
	Name     string        `json:"name"`
	Records  int           `json:"records"` // fetched this run
	Stored   int           `json:"stored"`  // records of this source in the database after the crawl
	Removed  int           `json:"removed"` // records the source no longer lists
	Err      string        `json:"error,omitempty"`
	Partial  bool          `json:"partial,omitempty"`
	Duration time.Duration `json:"duration"`
}

// CrawlSummary reports what a catalog crawl did.
type CrawlSummary struct {
	Sources       []SourceResult          `json:"sources"`
	Merge         MergeStats              `json:"merge"`
	Write         store.ProblemWriteStats `json:"write"`
	TotalProblems int                     `json:"total_problems"`
	Fields        map[string]int          `json:"fields"`
	Statuses      map[string]int          `json:"statuses"`
	StartedAt     time.Time               `json:"started_at"`
	Duration      time.Duration           `json:"duration"`
}

func metaLastKey(name string) string { return "catalog.last." + name }

// Crawl fetches the sources, stores their records (a full-snapshot source replaces its
// records only when it succeeded completely; a failed source keeps its stored records),
// merges all stored records into canonical problems and rewrites the catalog.
func Crawl(ctx context.Context, st *store.Store, sources []Source, opt CrawlOptions) (CrawlSummary, error) {
	if opt.Concurrency <= 0 {
		opt.Concurrency = 6
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	start := opt.Now().UTC()
	t0 := time.Now()
	sum := CrawlSummary{StartedAt: start}

	results := make([]SourceResult, len(sources))
	batches := make([][]model.Problem, len(sources))
	errs := make([]error, len(sources))
	sem := make(chan struct{}, opt.Concurrency)
	var wg sync.WaitGroup
	for i, s := range sources {
		wg.Add(1)
		go func(i int, s Source) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ts := time.Now()
			recs, err := s.Fetch(ctx)
			r := SourceResult{Name: s.Name(), Records: len(recs), Duration: time.Since(ts).Round(time.Millisecond)}
			if err != nil {
				r.Err = err.Error()
				var pe *PartialError
				r.Partial = errors.As(err, &pe) && len(recs) > 0
			}
			opt.Logf("catalog: %s: %d records in %v %s", r.Name, r.Records, r.Duration, r.Err)
			results[i], batches[i], errs[i] = r, recs, err
		}(i, s)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return sum, ctx.Err()
	}

	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return sum, err
	}
	defer tx.Rollback()
	for i, s := range sources {
		r := &results[i]
		if r.Err != "" && !r.Partial {
			continue // keep what is stored
		}
		replace := ""
		if s.Snapshot() && r.Err == "" {
			replace = s.Name()
		}
		n, err := store.SaveProblemRecords(ctx, tx, replace, batches[i], start)
		if err != nil {
			return sum, fmt.Errorf("save %s records: %w", s.Name(), err)
		}
		r.Removed = n
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaLastKey(s.Name()), start.Format(time.RFC3339)); err != nil {
			return sum, err
		}
	}
	recs, err := store.LoadProblemRecords(ctx, tx)
	if err != nil {
		return sum, err
	}
	problems, ms := Merge(recs)
	sum.Merge = ms
	sum.Write, err = store.SaveProblems(ctx, tx, problems, start)
	if err != nil {
		return sum, err
	}
	for _, p := range problems {
		if v, ok := metaFloat(p, "wiki_pageviews_90d"); ok {
			if err := store.SaveProblemSignals(ctx, tx, p.ID, map[string]float64{"wiki_pageviews_90d": v}, start); err != nil {
				return sum, err
			}
		}
	}
	sum.Fields, sum.Statuses = map[string]int{}, map[string]int{}
	for _, p := range problems {
		for _, f := range p.Fields {
			sum.Fields[string(f)]++
		}
		sum.Statuses[string(p.Status)]++
	}
	sum.TotalProblems = len(problems)
	sum.Duration = time.Since(t0).Round(time.Millisecond)
	sort.SliceStable(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	sum.Sources = results
	js, _ := json.Marshal(sum)
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('catalog.last_summary', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(js)); err != nil {
		return sum, err
	}
	if err := tx.Commit(); err != nil {
		return sum, err
	}
	stored, err := st.CountProblemRecords(ctx)
	if err != nil {
		return sum, err
	}
	for i := range sum.Sources {
		sum.Sources[i].Stored = stored[sum.Sources[i].Name]
	}
	return sum, nil
}

// PaperLookback is how far back the first paper-questions run reads feed papers.
const PaperLookback = 30 * 24 * time.Hour

// StorePapers returns an Items provider for NewPaperQuestions: feed papers first seen
// since the previous paper-questions run (minus 6 h overlap), or PaperLookback.
func StorePapers(st *store.Store, now time.Time) func(ctx context.Context) ([]model.Item, error) {
	return func(ctx context.Context) ([]model.Item, error) {
		since := now.Add(-PaperLookback)
		if last, err := st.GetMeta(ctx, metaLastKey(PaperQuestionsName)); err != nil {
			return nil, err
		} else if t, err := time.Parse(time.RFC3339, last); err == nil {
			since = t.Add(-6 * time.Hour)
		}
		return st.PapersSince(ctx, since, 50000)
	}
}
