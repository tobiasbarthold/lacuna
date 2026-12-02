package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sort"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/catalog"
	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/rank"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func init() {
	register("rank", "compute rankings (paper model, signals, impact/top, problem scores)", runRank)
}

func runRank(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("rank", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "database file (default <data-dir>/data/lacuna.db)")
	full := fs.Bool("full", false, "recompute every paper model score (default: new papers and the last 10 days)")
	offline := fs.Bool("offline", false, "do not fetch Wikipedia pageviews or OpenAlex citations (use stored values)")
	pvLimit := fs.Int("pageviews-limit", 0, "fetch pageviews for at most this many articles (0 = all)")
	top := fs.Int("top", 0, "after ranking, print the top N items per field (Top view) and problems")
	corpusFile := fs.String("corpus", "", "arXiv reference corpus for the paper model (default <data-dir>/data/corpus.db when it exists; lacuna corpus update)")
	jsonOut := fs.Bool("json", false, "print the summary as JSON")
	verbose := fs.Bool("v", false, "log progress to stderr")
	if err := parseFlags(fs, args); err != nil {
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
		logf = log.New(stderr, "", log.LstdFlags).Printf
	}
	start := time.Now()
	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	opt := rank.Options{Full: *full, Logf: logf}
	if *corpusFile == "" {
		if p := corpusPath(*dbPath); fileExists(p) {
			*corpusFile = p
		}
	}
	if *corpusFile != "" {
		c, err := corpus.Open(ctx, *corpusFile)
		if err != nil {
			return err
		}
		defer c.Close()
		opt.Corpus = c
		if n, err := c.Count(ctx); err == nil {
			logf("rank: arXiv corpus %s: %d papers", *corpusFile, n)
		}
	}
	if !*offline {
		client := httpx.New(httpx.Options{CacheDir: paths.HTTPCache(dir), Logf: logf, HostIntervals: catalog.HostIntervals()})
		opt.Pageviews = &rank.Pageviews{HTTP: client, Limit: *pvLimit}
		opt.Citations = &rank.Citations{HTTP: client}
	}
	stats, err := rank.Run(ctx, st, opt)
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(stats); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(stdout, "reference time: %s\n", stats.RefTime.Format(time.RFC3339))
		var ks []string
		for k := range stats.Kinds {
			ks = append(ks, string(k))
		}
		sort.Strings(ks)
		for _, k := range ks {
			s := stats.Kinds[model.Kind(k)]
			fmt.Fprintf(stdout, "items %-9s %6d (rescored %d) scorer %s\n", k, s.Items, s.Rescored, s.Scorer)
		}
		fmt.Fprintf(stdout, "problems: %d (wiki-backed %d, %d articles)\n", stats.Problems, stats.WikiProblems, stats.PageviewsTitles)
		if stats.PageviewsErr != "" {
			fmt.Fprintf(stdout, "pageviews errors: %s\n", truncate(stats.PageviewsErr, 300))
		}
		var tk []string
		for k := range stats.Timings {
			tk = append(tk, k)
		}
		sort.Strings(tk)
		fmt.Fprint(stdout, "timings:")
		for _, k := range tk {
			fmt.Fprintf(stdout, " %s=%s", k, stats.Timings[k])
		}
		fmt.Fprintf(stdout, "\ntotal: %v (%s)\n", time.Since(start).Round(time.Millisecond), *dbPath)
	}
	if *top > 0 {
		return printTop(ctx, st, *top, stdout)
	}
	return nil
}

// printTop prints the Top view per field (all kinds), the top papers by impact per field, and
// the top problems by score (sanity check of the ranking).
func printTop(ctx context.Context, st *store.Store, n int, w io.Writer) error {
	q := func(title, query string, args ...any) error {
		fmt.Fprintf(w, "\n%s\n", title)
		rows, err := st.DB.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		i := 0
		for rows.Next() {
			var v float64
			var kind, id, t string
			if err := rows.Scan(&v, &kind, &id, &t); err != nil {
				return err
			}
			i++
			fmt.Fprintf(w, "%3d. %8.4f %-8s %-28s %s\n", i, v, kind, truncate(id, 28), truncate(t, 90))
		}
		return rows.Err()
	}
	for _, f := range model.AllFields {
		if err := q(fmt.Sprintf("Top (all kinds) – %s", f), `SELECT s.value, i.kind, i.id, i.title FROM scores s JOIN items i ON i.id = s.owner_id
			WHERE s.owner_kind = 'item' AND s.scorer = ? AND EXISTS (SELECT 1 FROM json_each(i.fields) WHERE value = ?)
			ORDER BY s.value DESC, i.id LIMIT ?`, rank.ScorerTop, string(f), n); err != nil {
			return err
		}
		if err := q(fmt.Sprintf("Papers by model score – %s", f), `SELECT s.value, i.kind, i.id, i.title FROM scores s JOIN items i ON i.id = s.owner_id
			WHERE s.owner_kind = 'item' AND s.scorer = ? AND i.kind = 'paper' AND EXISTS (SELECT 1 FROM json_each(i.fields) WHERE value = ?)
			ORDER BY s.value DESC, i.id LIMIT ?`, rank.ScorerRaw, string(f), n); err != nil {
			return err
		}
	}
	for _, f := range model.AllFields {
		if err := q(fmt.Sprintf("Open problems by score – %s", f), `SELECT s.value, p.status, p.id, p.title FROM scores s JOIN problems p ON p.id = s.owner_id
			WHERE s.owner_kind = 'problem' AND s.scorer = ? AND EXISTS (SELECT 1 FROM json_each(p.fields) WHERE value = ?)
			ORDER BY s.value DESC, p.id LIMIT ?`, rank.ScorerProblem, string(f), n); err != nil {
			return err
		}
	}
	return nil
}
