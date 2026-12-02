package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/inuse"
	"github.com/tobiasbarthold/lacuna/internal/paths"
	"github.com/tobiasbarthold/lacuna/internal/snapshot"
)

func init() {
	register("snapshot", "build or verify a data snapshot (snapshot build|verify)", runSnapshot)
	register("update", "download the latest data snapshot (incremental where possible)", runUpdate)
}

func runSnapshot(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "build" && args[0] != "verify") {
		fmt.Fprintln(stderr, "Usage: lacuna snapshot build|verify [flags]  (-h for flags)")
		return errUsage
	}
	if args[0] == "verify" {
		return runSnapshotVerify(ctx, args[1:], stdout, stderr)
	}
	fs := newFlagSet("snapshot build", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "pipeline database (default <data-dir>/data/lacuna.db)")
	out := fs.String("out", "", "output directory for manifest.json, lacuna.db.zst and the delta (required)")
	prev := fs.String("prev", "", "previous snapshot database (as downloaded) to write a delta against")
	prevManifest := fs.String("prev-manifest", "", "previous manifest.json (its deltas are carried over)")
	keep := fs.Int("keep-deltas", 7, "deltas kept in the manifest")
	maxAge := fs.String("max-item-age", "", "drop feed items first seen and published longer ago (e.g. 365d; default keep all)")
	linkedAge := fs.String("linked-item-age", "", "keep items that address a problem up to this age (e.g. 90d; default = max-item-age)")
	maxSize := fs.Int64("max-size", 0, "hard limit of the compressed snapshot in bytes: prune items further, fail at --min-item-age (0 = no limit)")
	minAge := fs.String("min-item-age", "30d", "item retention the size guard never goes below")
	dropVec := fs.Bool("drop-item-vectors", false, "drop item embeddings (recomputable with lacuna link)")
	level := fs.Int("level", int(snapshot.DefaultLevel), "zstd level 1 (fastest) .. 4 (best)")
	ver := fs.String("version", "", "snapshot version (default UTC build time, 20061212T150405Z)")
	jsonOut := fs.Bool("json", false, "print the manifest as JSON")
	verbose := fs.Bool("v", false, "log progress to stderr")
	if err := parseFlags(fs, args[1:]); err != nil {
		return err
	}
	if *out == "" {
		fmt.Fprintln(stderr, "--out is required")
		return errUsage
	}
	dir, err := paths.DataDir(*dataDir)
	if err != nil {
		return err
	}
	if *dbPath == "" {
		*dbPath = paths.SnapshotDB(dir)
	}
	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("pipeline database: %w", err)
	}
	age, err := parseAge(*maxAge)
	if err != nil {
		return err
	}
	lage, err := parseAge(*linkedAge)
	if err != nil {
		return err
	}
	mage, err := parseAge(*minAge)
	if err != nil {
		return err
	}
	opt := snapshot.BuildOptions{Source: *dbPath, OutDir: *out, PrevDB: *prev, KeepDeltas: *keep, MaxItemAge: age,
		LinkedItemAge: lage, MaxBytes: *maxSize, MinItemAge: mage,
		DropItemVectors: *dropVec, Version: *ver, Level: snapshot.Level(*level)}
	if *verbose {
		opt.Logf = log.New(stderr, "", log.LstdFlags).Printf
	}
	if *prevManifest != "" {
		if opt.PrevManifest, err = snapshot.ReadManifest(*prevManifest); err != nil {
			return err
		}
	}
	m, err := snapshot.Build(ctx, opt)
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(m)
	}
	fmt.Fprintf(stdout, "snapshot %s (schema %d) in %s, %.1f s\n", m.Version, m.Schema, *out, m.BuildSeconds)
	fmt.Fprintf(stdout, "  %-40s %s (raw %s)\n", m.Full.Name, mb(m.Full.Size), mb(m.Full.RawSize))
	for _, d := range m.Deltas {
		fmt.Fprintf(stdout, "  %-40s %s (%d upserts, %d deletes)\n", d.Name, mb(d.Size), d.Upserts, d.Deletes)
	}
	fmt.Fprintf(stdout, "  content hash %s\n  tables %v\n  pruned %v (item retention %.0f days)\n  models %v\n", m.ContentHash, m.Tables, m.Pruned, m.ItemAgeDays, m.Models)
	return nil
}

func runSnapshotVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("snapshot verify", stderr, "[flags]")
	dir := fs.String("dir", "", "snapshot directory with manifest.json (required)")
	base := fs.String("base", "", "older snapshot database: also replay the delta chain from it")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *dir == "" {
		fmt.Fprintln(stderr, "--dir is required")
		return errUsage
	}
	res, err := snapshot.Verify(ctx, *dir, *base)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "ok: snapshot %s, content hash %s, %d tables, %d deltas checked", res.Version, res.ContentHash[:16], len(res.Tables), res.Deltas)
	if res.BaseApplied != "" {
		fmt.Fprintf(stdout, ", delta chain from %s replays to the same hash", res.BaseApplied)
	}
	fmt.Fprintln(stdout)
	return nil
}

func runUpdate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("update", stderr, "[flags]")
	dataDir := fs.String("data-dir", "", "data directory (default ~/.lacuna; respects $LACUNA_DATA_DIR, $XDG_DATA_HOME, %APPDATA%)")
	dbPath := fs.String("db", "", "database file (default <data-dir>/data/lacuna.db)")
	from := fs.String("from", "", "snapshot source: GitHub release API URL, http(s) base URL or local directory (default the data-latest release)")
	full := fs.Bool("full", false, "always download the full snapshot")
	replaceLocal := fs.Bool("replace-local", false, "replace a locally crawled database (not from a snapshot) with the snapshot")
	jsonOut := fs.Bool("json", false, "print the result as JSON")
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
	// Windows cannot replace the file while `lacuna serve`/`mcp` or the desktop app has it open:
	// say so before downloading, and check again right before the swap.
	if err := inuse.Check(*dbPath); err != nil {
		return err
	}
	client := httpx.New(httpx.Options{Logf: logf})
	src, err := snapshot.NewSource(*from, client, os.Getenv("GITHUB_TOKEN"))
	if err != nil {
		return err
	}
	res, err := snapshot.Update(ctx, snapshot.UpdateOptions{DB: *dbPath, Source: src, Full: *full, ReplaceLocal: *replaceLocal, Logf: logf,
		BeforeSwap: func() error { return inuse.Check(*dbPath) }})
	if errors.Is(err, snapshot.ErrLocalDatabase) {
		return fmt.Errorf("%w.\nYour crawl would be lost: copy the file elsewhere (or use --data-dir for the snapshot), then rerun with --replace-local", err)
	}
	if err != nil {
		return err
	}
	if *jsonOut {
		return json.NewEncoder(stdout).Encode(res)
	}
	switch res.Mode {
	case "up-to-date":
		fmt.Fprintf(stdout, "already at snapshot %s\n", res.To)
	default:
		fmt.Fprintf(stdout, "updated %s → %s (%s", orNone(res.From), res.To, res.Mode)
		if res.Deltas > 0 {
			fmt.Fprintf(stdout, ", %d deltas", res.Deltas)
		}
		fmt.Fprintf(stdout, ", %s downloaded, %v)\n", mb(res.Downloaded), res.Duration.Round(time.Millisecond))
		if res.Fallback != "" && res.Mode == "full" {
			fmt.Fprintf(stdout, "  full download because: %s\n", res.Fallback)
		}
		fmt.Fprintf(stdout, "  database: %s\n", filepath.Clean(*dbPath))
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func mb(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/1e6) }

// parseAge accepts 365d, 48h or a Go duration; "" means 0.
func parseAge(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n >= 0 {
			return time.Duration(n) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid age %q (use 365d or 48h)", s)
	}
	return d, nil
}
