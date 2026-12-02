package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/paths"
)

func init() {
	register("corpus", "arXiv reference corpus for the paper ranker: corpus update | status (docs/ranking.md §10)", runCorpus)
}

// corpusPath is the corpus file next to the database.
func corpusPath(dbPath string) string { return filepath.Join(filepath.Dir(dbPath), "corpus.db") }

// oaiInterval: arXiv asks harvesters to keep a few seconds between OAI-PMH requests.
const oaiInterval = 3 * time.Second

func runCorpus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "update" && args[0] != "status") {
		fmt.Fprintln(stderr, "Usage: lacuna corpus update|status [flags]")
		return errUsage
	}
	fs := newFlagSet("corpus "+args[0], stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	file := fs.String("file", "", "corpus file (default <data-dir>/data/corpus.db)")
	days := fs.Int("days", 100, "v1 days to keep (the ranker looks back 90 days + rescoring slack)")
	budget := fs.Duration("budget", 0, "stop after this long and resume on the next update (0 = no limit)")
	verbose := fs.Bool("v", false, "log progress to stderr")
	if err := parseFlags(fs, args[1:]); err != nil {
		return err
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	if *file == "" {
		*file = corpusPath(paths.SnapshotDB(dir))
	}
	if err := os.MkdirAll(filepath.Dir(*file), 0o755); err != nil {
		return err
	}
	c, err := corpus.Open(ctx, *file)
	if err != nil {
		return err
	}
	defer c.Close()
	enc := json.NewEncoder(stdout)
	if args[0] == "status" {
		n, err := c.Count(ctx)
		if err != nil {
			return err
		}
		cov, err := c.Coverage(ctx)
		if err != nil {
			return err
		}
		until, _ := c.Meta(ctx, corpus.MetaHarvestedUntil)
		return enc.Encode(map[string]any{"file": *file, "papers": n, "coverage": cov, "harvested_until": until})
	}
	logf := func(string, ...any) {}
	if *verbose {
		logf = log.New(stderr, "", log.LstdFlags).Printf
	}
	client := httpx.New(httpx.Options{CacheDir: paths.HTTPCache(dir), Logf: logf,
		HostIntervals: map[string]time.Duration{"oaipmh.arxiv.org": oaiInterval}, MaxBackoff: 5 * time.Minute})
	m, err := embed.LoadDefault(ctx, client, dir, "")
	if err != nil {
		return fmt.Errorf("embedding model: %w", err)
	}
	st, err := corpus.Update(ctx, c, corpus.UpdateOptions{Harvester: &corpus.Harvester{HTTP: client, Logf: logf},
		Encoder: m, Model: embed.DefaultModel, Days: *days, Budget: *budget, Logf: logf})
	if err != nil {
		return err
	}
	return enc.Encode(st)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
