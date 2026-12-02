package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sort"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/link"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

func init() {
	register("link", "link papers and problems (embeddings, graph, PageRank, movement)", runLink)
}

func runLink(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("link", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "database file (default <data-dir>/data/lacuna.db)")
	modelName := fs.String("model", embed.DefaultModel, "embedding model")
	modelFile := fs.String("model-file", "", "use this local model file instead of downloading <data-dir>/models/model-<model>")
	full := fs.Bool("full", false, "recompute all embedding edges even if nothing changed")
	embedOnly := fs.Bool("embed-only", false, "only store missing or changed vectors (no edges, scores or run mark)")
	knnFile := fs.String("knn", "", "take item->problem and problem<->problem edges from this kNN file (SPECTER2, pipeline/embed/specter_link.py) instead of the query model")
	jsonOut := fs.Bool("json", false, "print the summary as JSON")
	verbose := fs.Bool("v", false, "log progress to stderr")
	query := fs.String("query", "", "instead of linking: print the problems closest to this text (idea -> problems, embeddings only)")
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
	var m *embed.Model
	if *modelFile != "" {
		m, err = embed.Load(*modelFile)
	} else {
		client := httpx.New(httpx.Options{MaxBodyBytes: 512 << 20, Logf: logf})
		m, err = embed.LoadDefault(ctx, client, dir, *modelName)
	}
	if err != nil {
		return err
	}
	logf("link: model %s (%d x %d) loaded in %v", m.Name, m.Rows, m.Dim, time.Since(start).Round(time.Millisecond))
	st, err := store.Open(ctx, *dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	if *query != "" {
		return linkQuery(ctx, st, m, *query, stdout)
	}
	opt := link.Options{Model: m.Name, Dim: m.Dim, Full: *full, EmbedOnly: *embedOnly, Logf: logf}
	if *knnFile != "" {
		t := time.Now()
		if opt.KNN, err = link.LoadKNN(*knnFile); err != nil {
			return err
		}
		logf("link: kNN %s (%s, %d items, %d problems, %d without vector) read in %v", *knnFile, opt.KNN.Model,
			len(opt.KNN.Items), opt.KNN.Problems, len(opt.KNN.MissingProblems), time.Since(t).Round(time.Millisecond))
	}
	stats, err := link.Run(ctx, st, m, opt)
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(stats)
	}
	fmt.Fprintf(stdout, "embedded: %d items, %d problems (model %s)\n", stats.EmbeddedItems, stats.EmbeddedProblems, m.Name)
	fmt.Fprintf(stdout, "linked: %d items -> problems; related recomputed for %d problems (edges: %s)\n", stats.LinkedItems, stats.RelatedProblems, stats.EdgeModel)
	var keys []string
	for k := range stats.Edges {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(stdout, "edges %-24s %d\n", k, stats.Edges[k])
	}
	fmt.Fprintf(stdout, "pagerank: %d problems; momentum: %d problems (7d), %d (30d)\n", stats.PageRankNodes, stats.Momentum7, stats.Momentum30)
	var tk []string
	for k := range stats.Timings {
		tk = append(tk, k)
	}
	sort.Strings(tk)
	fmt.Fprint(stdout, "timings:")
	for _, k := range tk {
		fmt.Fprintf(stdout, " %s=%v", k, stats.Timings[k])
	}
	fmt.Fprintf(stdout, "\ntotal: %v (%s)\n", time.Since(start).Round(time.Millisecond), *dbPath)
	return nil
}

func linkQuery(ctx context.Context, st *store.Store, m *embed.Model, q string, stdout io.Writer) error {
	t := time.Now()
	s, err := link.NewSearch(ctx, st, m, m.Name, m.Dim)
	if err != nil {
		return err
	}
	loadT := time.Since(t)
	t = time.Now()
	hits := s.Problems(q, 10)
	searchT := time.Since(t)
	fmt.Fprintf(stdout, "query %q: %d problems indexed (load %v), search %v\n", q, s.Len(), loadT.Round(time.Millisecond), searchT.Round(time.Microsecond))
	for _, h := range hits {
		p, ok, err := st.GetProblem(ctx, h.ID)
		if err != nil {
			return err
		}
		title := h.ID
		if ok {
			title = p.Title
		}
		fmt.Fprintf(stdout, "  %.3f  %-40s %s\n", h.Score, h.ID, truncate(title, 90))
	}
	return nil
}
