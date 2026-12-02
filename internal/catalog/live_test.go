//go:build live

// Live smoke tests against the real catalog endpoints (run on GitHub Actions):
//
//	go test -tags live ./internal/catalog/...
//
// Each source is limited to a few requests (lefttosolve: 2 pages + 1 detail; Open Problem
// Garden: first index page per category at its 10 s Crawl-Delay; 5 pageview lookups).
// Responses are cached in .cache/live-http so the real crawl in the workflow reuses them.
package catalog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

func liveEnv(t *testing.T) Env {
	t.Helper()
	dir := os.Getenv("LACUNA_LIVE_CACHE")
	if dir == "" {
		abs, err := filepath.Abs(filepath.Join("..", "..", ".cache", "live-http"))
		if err != nil {
			t.Fatal(err)
		}
		dir = abs
	}
	return Env{HTTP: httpx.New(httpx.Options{CacheDir: dir, DefaultTTL: time.Hour, HostIntervals: HostIntervals(), Logf: t.Logf}), Logf: t.Logf}
}

func checkRecords(t *testing.T, recs []model.Problem, min int) {
	t.Helper()
	if len(recs) < min {
		t.Fatalf("got %d records, want >= %d", len(recs), min)
	}
	prefix := strings.SplitN(recs[0].ID, ":", 2)[0] + ":"
	for _, r := range recs {
		if !strings.HasPrefix(r.ID, prefix) || r.Title == "" || r.SourceURL == "" || r.Attribution == "" || r.Status == "" {
			t.Errorf("incomplete record: %+v", r)
			return
		}
		if r.License == model.LicenseLinkOnly && r.Statement != "" {
			t.Errorf("link-only record with text: %s", r.ID)
		}
	}
	t.Logf("%d records, e.g. %s | %s | %s", len(recs), recs[0].ID, recs[0].Title, recs[0].License)
}

func TestLiveCatalog(t *testing.T) {
	env := liveEnv(t)
	t.Run("lefttosolve", func(t *testing.T) {
		t.Parallel()
		s := NewLeftToSolve(env)
		s.maxPages, s.DetailLimit = 2, 1
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		recs, err := s.Fetch(ctx)
		var pe *PartialError
		if err != nil && !(errors.As(err, &pe) && strings.Contains(err.Error(), "problems")) {
			t.Fatalf("fetch: %v", err) // only the "got N of M problems" partial is expected (2 pages)
		}
		checkRecords(t, recs, 390)
	})
	t.Run("formal-conjectures", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		recs, err := NewFormalConjectures(env).Fetch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		checkRecords(t, recs, 4000)
	})
	t.Run("erdosproblems", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		recs, err := NewErdos(env).Fetch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		checkRecords(t, recs, 1100)
	})
	t.Run("wikipedia", func(t *testing.T) {
		t.Parallel()
		s := NewWikipedia(env)
		s.PageviewLimit = 5
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		recs, err := s.Fetch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		checkRecords(t, recs, 450)
		phys, views := 0, 0
		for _, r := range recs {
			if r.Fields[0] == model.FieldPhysics {
				phys++
			}
			if v, _ := r.Meta["wiki_pageviews_90d"].(float64); v > 0 {
				views++
			}
		}
		if phys < 60 || views == 0 {
			t.Errorf("physics entries %d, entries with pageviews %d", phys, views)
		}
	})
	t.Run("openproblemgarden", func(t *testing.T) {
		t.Parallel()
		s := NewOPG(env)
		s.maxPages = 1
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		recs, err := s.Fetch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		checkRecords(t, recs, 100)
	})
}
