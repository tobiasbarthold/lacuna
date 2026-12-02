package feed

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
	Since       time.Time        // zero: per source, the last successful fetch (minus overlap) or DefaultLookback
	Concurrency int              // parallel sources (default 4)
	Now         func() time.Time // default time.Now
	TitleWindow time.Duration    // stored items considered for title matching (default 60 days)
	Logf        func(format string, args ...any)
}

// DefaultLookback is how far back a source's first crawl reaches.
const DefaultLookback = 7 * 24 * time.Hour

// fetchOverlap is re-read on incremental crawls so late-arriving entries are not missed.
const fetchOverlap = 6 * time.Hour

// SourceResult is the outcome of one source in a crawl.
type SourceResult struct {
	Name     string        `json:"name"`
	Since    time.Time     `json:"since"`
	Fetched  int           `json:"fetched"`
	Err      string        `json:"error,omitempty"`
	Partial  bool          `json:"partial,omitempty"`
	Duration time.Duration `json:"duration"`
}

// CrawlSummary reports what a crawl did.
type CrawlSummary struct {
	Sources    []SourceResult `json:"sources"`
	Merge      MergeStats     `json:"merge"`
	New        int            `json:"new"`
	Updated    int            `json:"updated"`
	Dropped    int            `json:"dropped"` // merged items without any field (out of scope)
	Renamed    int            `json:"renamed"`
	TotalItems int            `json:"total_items"`
	StartedAt  time.Time      `json:"started_at"`
	Duration   time.Duration  `json:"duration"`
}

func metaLastKey(name string) string { return "crawl.last." + name }

type storeBackend struct{ q store.Querier }

func (b storeBackend) ResolveKey(ctx context.Context, key string) (string, bool, error) {
	return store.ResolveKey(ctx, b.q, key)
}

func (b storeBackend) LoadItem(ctx context.Context, id string) (model.Item, bool, error) {
	return store.GetItem(ctx, b.q, id)
}

// Crawl fetches all sources concurrently (bounded), merges duplicates across
// sources and with stored items, and writes items, sources and signals.
// A failing source does not fail the crawl; its error is in the summary.
func Crawl(ctx context.Context, st *store.Store, sources []Source, opt CrawlOptions) (CrawlSummary, error) {
	if opt.Concurrency <= 0 {
		opt.Concurrency = 4
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.TitleWindow == 0 {
		opt.TitleWindow = 60 * 24 * time.Hour
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	start := opt.Now().UTC()
	t0 := time.Now()
	sum := CrawlSummary{StartedAt: start}

	// Resolve per-source since.
	sinces := make([]time.Time, len(sources))
	for i, s := range sources {
		since := opt.Since
		if since.IsZero() {
			last, err := st.GetMeta(ctx, metaLastKey(s.Name()))
			if err != nil {
				return sum, err
			}
			if t, err := time.Parse(time.RFC3339, last); err == nil {
				since = t.Add(-fetchOverlap)
			} else {
				since = start.Add(-DefaultLookback)
			}
		}
		sinces[i] = since.UTC()
	}

	// Fetch concurrently.
	results := make([]SourceResult, len(sources))
	batches := make([][]model.Item, len(sources))
	sem := make(chan struct{}, opt.Concurrency)
	var wg sync.WaitGroup
	for i, s := range sources {
		wg.Add(1)
		go func(i int, s Source) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ts := time.Now()
			items, err := s.Fetch(ctx, sinces[i])
			r := SourceResult{Name: s.Name(), Since: sinces[i], Fetched: len(items), Duration: time.Since(ts).Round(time.Millisecond)}
			if err != nil {
				r.Err = err.Error()
				var pe *PartialError
				r.Partial = errors.As(err, &pe)
			}
			opt.Logf("crawl: %s: %d items in %v %s", r.Name, r.Fetched, r.Duration, r.Err)
			results[i] = r
			batches[i] = items
		}(i, s)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return sum, ctx.Err()
	}
	sum.Sources = results

	// Merge.
	recent, err := st.RecentTitles(ctx, start.Add(-opt.TitleWindow))
	if err != nil {
		return sum, err
	}
	refs := make([]TitleRef, len(recent))
	for i, r := range recent {
		refs[i] = TitleRef{ID: r.ID, Title: r.Title}
	}
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return sum, err
	}
	defer tx.Rollback()
	m := NewMerger(storeBackend{q: tx}, refs)
	for _, items := range batches {
		for _, it := range items {
			if err := m.Add(ctx, it); err != nil {
				return sum, fmt.Errorf("merge %s: %w", it.ID, err)
			}
		}
	}
	sum.Merge = m.Stats

	// Write.
	for _, r := range m.Renames() {
		if err := store.RenameItem(ctx, tx, r.From, r.To); err != nil {
			return sum, err
		}
		sum.Renamed++
	}
	for _, it := range m.Items() {
		if len(it.Fields) == 0 {
			sum.Dropped++
			continue
		}
		if m.IsStored(it) {
			sum.Updated++
		} else {
			sum.New++
		}
		if err := store.SaveItem(ctx, tx, it, CanonicalURL(it.URL), m.Observed(it.ID), start); err != nil {
			return sum, fmt.Errorf("save %s: %w", it.ID, err)
		}
	}
	for i, r := range results {
		if r.Err == "" || r.Partial {
			if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value`, metaLastKey(sources[i].Name()), start.Format(time.RFC3339)); err != nil {
				return sum, err
			}
		}
	}
	sum.Duration = time.Since(t0).Round(time.Millisecond)
	js, _ := json.Marshal(sum)
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('crawl.last_summary', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(js)); err != nil {
		return sum, err
	}
	if err := tx.Commit(); err != nil {
		return sum, err
	}
	sum.TotalItems, err = st.CountItems(ctx)
	sort.SliceStable(sum.Sources, func(i, j int) bool { return sum.Sources[i].Name < sum.Sources[j].Name })
	return sum, err
}
