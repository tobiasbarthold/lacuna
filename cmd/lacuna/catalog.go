package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/catalog"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// catalogLLM returns the LLM used by `crawl --catalog --extractor llm`. The LLM backends
// (internal/llm) plug in here; while it is nil the LLM extractor is unavailable.
var catalogLLM func() (catalog.LLM, error)

type catalogCrawlArgs struct {
	sources   string
	extractor string
	jsonOut   bool
	logf      func(string, ...any)
	cacheDir  string
	dbPath    string
	// --extractor llm (package F): backend flags, papers per run, wall-clock budget
	dataDir   string
	llm       llmFlags
	maxLLM    int
	llmBudget time.Duration
}

// newPaperQuestions builds the LLM paper-question source (internal/paperq, set in llm.go);
// the heuristic extractor uses catalog.NewPaperQuestions.
var newPaperQuestions func(ctx context.Context, st *store.Store, a catalogCrawlArgs, client *httpx.Client) (catalog.Source, error)

// newExtractor builds the paper-question extractor named by --extractor.
func newExtractor(name string) (catalog.QuestionExtractor, error) {
	switch name {
	case "", "heuristic":
		return catalog.HeuristicExtractor{}, nil
	case "llm":
		if newPaperQuestions != nil {
			return catalog.HeuristicExtractor{}, nil // replaced by the paperq source in runCatalogCrawl
		}
		if catalogLLM == nil {
			return nil, fmt.Errorf("--extractor llm: no LLM backend is available in this build")
		}
		l, err := catalogLLM()
		if err != nil {
			return nil, fmt.Errorf("--extractor llm: %w", err)
		}
		// fall back to the heuristic per paper when the backend fails
		return catalog.FallbackExtractor{Primary: catalog.LLMExtractor{LLM: l}, Fallback: catalog.HeuristicExtractor{}}, nil
	}
	return nil, fmt.Errorf("unknown --extractor %q (heuristic, llm)", name)
}

func runCatalogCrawl(ctx context.Context, a catalogCrawlArgs, stdout io.Writer) error {
	ex, err := newExtractor(a.extractor)
	if err != nil {
		return err
	}
	client := httpx.New(httpx.Options{CacheDir: a.cacheDir, Logf: a.logf, HostIntervals: catalog.HostIntervals()})
	env := catalog.Env{HTTP: client, Logf: a.logf}
	st, err := store.Open(ctx, a.dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	var pq catalog.Source = catalog.NewPaperQuestions(catalog.StorePapers(st, time.Now().UTC()), ex)
	if a.extractor == "llm" && newPaperQuestions != nil {
		if pq, err = newPaperQuestions(ctx, st, a, client); err != nil {
			return err
		}
	}
	all := append(catalog.All(env), pq)
	srcs, err := catalog.Select(all, a.sources)
	if err != nil {
		return err
	}
	sum, err := catalog.Crawl(ctx, st, srcs, catalog.CrawlOptions{Logf: a.logf})
	if err != nil {
		return err
	}
	if _, err := client.PruneCache(7 * 24 * time.Hour); err != nil {
		a.logf("prune cache: %v", err)
	}
	if a.jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(sum)
	}
	printCatalogSummary(stdout, sum, a.dbPath)
	failed := 0
	for _, r := range sum.Sources {
		if r.Err != "" && !r.Partial {
			failed++
		}
	}
	if failed == len(sum.Sources) && failed > 0 {
		return fmt.Errorf("all %d catalog sources failed", failed)
	}
	return nil
}

func printCatalogSummary(w io.Writer, s catalog.CrawlSummary, db string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SOURCE\tFETCHED\tSTORED\tREMOVED\tTIME\tSTATUS")
	for _, r := range s.Sources {
		status := "ok"
		if r.Err != "" {
			status = "error (stored records kept): " + truncate(r.Err, 120)
			if r.Partial {
				status = "partial: " + truncate(r.Err, 120)
			}
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%v\t%s\n", r.Name, r.Records, r.Stored, r.Removed, r.Duration.Round(100*time.Millisecond), status)
	}
	tw.Flush()
	m := s.Merge
	fmt.Fprintf(w, "\nrecords: %d (dropped %d out of scope) -> %d problems; %d merged duplicates, %d cross-source problems\n",
		m.Records, m.Dropped, m.Problems, m.Merged, m.CrossSource)
	fmt.Fprintf(w, "merges by key: %s\n", countList(m.ByKey))
	fmt.Fprintf(w, "fields: %s\n", countList(s.Fields))
	fmt.Fprintf(w, "status: %s\n", countList(s.Statuses))
	fmt.Fprintf(w, "catalog: %d new, %d updated, %d unchanged, %d removed\n", s.Write.New, s.Write.Updated, s.Write.Unchanged, s.Write.Removed)
	fmt.Fprintf(w, "database: %s (%d problems) in %v\n", db, s.TotalProblems, s.Duration.Round(100*time.Millisecond))
}

func countList(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}
