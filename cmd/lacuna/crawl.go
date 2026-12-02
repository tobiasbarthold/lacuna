package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func init() {
	register("crawl", "fetch new feed items from all sources into the local database", runCrawl)
}

// parseSince accepts RFC 3339, YYYY-MM-DD, or a look-back like 48h / 7d.
func parseSince(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), nil
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n >= 0 {
			return now.AddDate(0, 0, -n).UTC(), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("invalid --since %q (use 2026-11-30, RFC 3339, 48h or 7d)", s)
}

func runCrawl(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("crawl", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "database file (default <data-dir>/data/lacuna.db)")
	sources := fs.String("sources", "", "comma-separated sources to crawl (default all): "+sourceNames())
	sinceFlag := fs.String("since", "", "fetch items since this time instead of each source's last crawl (2026-11-30, RFC 3339, 48h, 7d)")
	concurrency := fs.Int("concurrency", 4, "sources fetched in parallel")
	jsonOut := fs.Bool("json", false, "print the summary as JSON")
	verbose := fs.Bool("v", false, "log HTTP retries and per-source progress to stderr")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	now := time.Now().UTC()
	since, err := parseSince(*sinceFlag, now)
	if err != nil {
		return err
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	if *dbPath == "" {
		*dbPath = paths.SnapshotDB(dir)
	}
	logf := func(string, ...any) {}
	if *verbose {
		l := log.New(stderr, "", log.LstdFlags)
		logf = l.Printf
	}
	client := httpx.New(httpx.Options{
		CacheDir: paths.HTTPCache(dir),
		Logf:     logf,
		HostIntervals: map[string]time.Duration{
			"rss.arxiv.org":          3 * time.Second, // arXiv asks for one request every 3 s
			"api.github.com":         githubInterval(),
			"github.com":             3 * time.Second,
			"api.stackexchange.com":  2 * time.Second,
			"hn.algolia.com":         time.Second,
			"inspirehep.net":         time.Second,
			"huggingface.co":         time.Second,
			"www.quantamagazine.org": 2 * time.Second,
		},
	})
	env := feed.Env{HTTP: client, GitHubToken: os.Getenv("GITHUB_TOKEN")}
	srcs, err := feed.Select(feed.All(env), *sources)
	if err != nil {
		return err
	}
	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	sum, err := feed.Crawl(ctx, st, srcs, feed.CrawlOptions{Since: since, Concurrency: *concurrency, Logf: logf})
	if err != nil {
		return err
	}
	if _, err := client.PruneCache(7 * 24 * time.Hour); err != nil {
		logf("prune cache: %v", err)
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(sum)
	}
	printSummary(stdout, sum, *dbPath)
	failed := 0
	for _, r := range sum.Sources {
		if r.Err != "" && !r.Partial {
			failed++
		}
	}
	if failed == len(sum.Sources) && failed > 0 {
		return fmt.Errorf("all %d sources failed", failed)
	}
	return nil
}

// githubInterval keeps unauthenticated search under 10 requests/minute.
func githubInterval() time.Duration {
	if os.Getenv("GITHUB_TOKEN") != "" {
		return 2500 * time.Millisecond // 30/min authenticated search limit
	}
	return 7 * time.Second
}

func sourceNames() string {
	var n []string
	for _, s := range feed.All(feed.Env{}) {
		n = append(n, s.Name())
	}
	return strings.Join(n, ",")
}

func printSummary(w io.Writer, s feed.CrawlSummary, db string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SOURCE\tSINCE\tITEMS\tTIME\tSTATUS")
	for _, r := range s.Sources {
		status := "ok"
		if r.Err != "" {
			status = "error: " + truncate(r.Err, 120)
			if r.Partial {
				status = "partial: " + truncate(r.Err, 120)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%v\t%s\n", r.Name, r.Since.Format("2006-01-02 15:04"), r.Fetched, r.Duration.Round(100*time.Millisecond), status)
	}
	tw.Flush()
	m := s.Merge
	fmt.Fprintf(w, "\nitems: %d new, %d updated, %d re-keyed, %d dropped (no field)\n", s.New, s.Updated, s.Renamed, s.Dropped)
	fmt.Fprintf(w, "merges: %d of %d incoming (cross-source %d; by id/url %d, by title %d)\n", m.Merged, m.Incoming, m.CrossSource, m.ByKey, m.ByTitle)
	fmt.Fprintf(w, "database: %s (%d items) in %v\n", db, s.TotalItems, s.Duration.Round(100*time.Millisecond))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
