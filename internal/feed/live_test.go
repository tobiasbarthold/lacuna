//go:build live

// Live smoke tests against the real endpoints. Run with:
//
//	go test -tags live ./internal/feed/...
//
// Responses are cached on disk (repo .cache/live-http, 1 h) so reruns do not hit
// the endpoints again; each endpoint is requested at most a few times per run.
package feed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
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
	tok := os.Getenv("GITHUB_TOKEN")
	return Env{
		HTTP: httpx.New(httpx.Options{CacheDir: dir, DefaultTTL: time.Hour, HostIntervals: HostIntervals(tok != ""),
			Logf: t.Logf}),
		GitHubToken: tok,
	}
}

func TestLiveSources(t *testing.T) {
	env := liveEnv(t)
	since := time.Now().Add(-72 * time.Hour)
	mins := map[string]int{"arxiv": 500, "hf-papers": 10, "hf-models": 30, "hn": 3, "github": 10, "github-trending": 1,
		"quanta": 1, "mathoverflow": 10, "inspire": 20, "labs": 3}
	if wd := time.Now().UTC().Weekday(); wd == time.Saturday || wd == time.Sunday {
		mins["arxiv"] = 0 // no announcements on weekends: the daily feeds may be empty
	}
	for _, s := range All(env) {
		s := s
		t.Run(s.Name(), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			src := since
			if s.Name() == "quanta" || s.Name() == "labs" {
				src = time.Now().AddDate(0, 0, -30) // these publish a few times a week
			}
			t0 := time.Now()
			items, err := s.Fetch(ctx, src)
			var pe *PartialError
			if err != nil && !errors.As(err, &pe) {
				t.Fatalf("fetch: %v", err)
			}
			if pe != nil {
				t.Errorf("partial failure: %v", pe)
			}
			checkItems(t, s.Name(), items, mins[s.Name()])
			withSignals := 0
			for _, it := range items {
				if len(it.Signals) > 0 {
					withSignals++
				}
			}
			t.Logf("%s: %d items (%d with signals) in %v", s.Name(), len(items), withSignals, time.Since(t0).Round(time.Millisecond))
		})
	}
}

// TestLiveLabFeeds checks that every configured AI lab feed responds and parses.
func TestLiveLabFeeds(t *testing.T) {
	env := liveEnv(t)
	for _, f := range LabFeeds {
		f := f
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			src := &syndicationSource{env: env, name: "labs", kind: "post", fallback: "ai", tagPfx: "lab:", feeds: []feedSpec{f}}
			items, err := src.Fetch(ctx, time.Time{})
			if err != nil {
				t.Fatalf("%s: %v", f.URL, err)
			}
			if len(items) == 0 {
				t.Fatalf("%s: no entries", f.URL)
			}
			t.Logf("%s: %d entries, newest %s", f.Name, len(items), items[0].PublishedAt.Format("2006-01-02"))
		})
	}
}
