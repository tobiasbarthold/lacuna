package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRobotsParseAndMatch(t *testing.T) {
	body := []byte(`
# comment
User-agent: Google-Extended
Disallow: /

User-agent: *
Allow: /topics/*?q=*
Disallow: /search$
Disallow: /*/raw/
Disallow: /topics/*/*?q=*
Disallow: /private
Disallow: /*?since=*
Crawl-delay: 2
`)
	r := parseRobots(body, "lacuna")
	cases := map[string]bool{
		"/":                       true,
		"/trending":               true,
		"/trending?since=daily":   false, // github.com: Disallow: /*?since=*
		"/search":                 false,
		"/search?q=x":             true, // $ anchors
		"/owner/repo/raw/main/x":  false,
		"/topics/go?q=x":          true,
		"/topics/go/sub?q=x":      false,
		"/private/thing":          false,
		"/privateer":              false, // prefix match
		"/api/literature?q=a%20b": true,
	}
	for p, want := range cases {
		if got := r.allowed(p); got != want {
			t.Errorf("allowed(%q) = %v, want %v", p, got, want)
		}
	}
	if r.crawlDelay != 2*time.Second {
		t.Errorf("crawl delay %v", r.crawlDelay)
	}
	// Specific group wins over *.
	r2 := parseRobots([]byte("User-agent: *\nDisallow:\n\nUser-agent: lacuna\nDisallow: /x\n"), "lacuna")
	if r2.allowed("/x/y") || !r2.allowed("/y") {
		t.Error("specific group not applied")
	}
	// Empty file allows all.
	if !parseRobots(nil, "lacuna").allowed("/anything") {
		t.Error("empty robots should allow")
	}
}

func newServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func TestUserAgentRobotsAndRetry(t *testing.T) {
	var calls atomic.Int32
	var ua atomic.Value
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.Write([]byte("User-agent: *\nDisallow: /secret\n"))
		case "/flaky":
			ua.Store(r.Header.Get("User-Agent"))
			if calls.Add(1) < 3 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Write([]byte("ok"))
		case "/limited":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	c := New(Options{DefaultInterval: time.Millisecond, MaxBackoff: 50 * time.Millisecond})
	ctx := context.Background()
	resp, err := c.Get(ctx, srv.URL+"/flaky")
	if err != nil || string(resp.Body) != "ok" {
		t.Fatalf("flaky: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 calls, got %d", calls.Load())
	}
	if got := ua.Load().(string); !strings.HasPrefix(got, "lacuna/") || !strings.Contains(got, "github.com/tobiasbarthold/lacuna") {
		t.Fatalf("user agent %q", got)
	}
	if _, err := c.Get(ctx, srv.URL+"/secret/x"); !errors.Is(err, ErrRobotsDisallowed) {
		t.Fatalf("expected robots error, got %v", err)
	}
	// Retry-After longer than MaxBackoff: give up immediately instead of hammering.
	start := time.Now()
	_, err = c.Get(ctx, srv.URL+"/limited")
	var se *StatusError
	if !errors.As(err, &se) || se.Code != 429 || time.Since(start) > 2*time.Second {
		t.Fatalf("limited: %v after %v", err, time.Since(start))
	}
	_, err = c.Get(ctx, srv.URL+"/missing")
	if !errors.As(err, &se) || se.Code != 404 {
		t.Fatalf("missing: %v", err)
	}
}

func TestRateLimitSpacing(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) })
	c := New(Options{DefaultInterval: 60 * time.Millisecond, IgnoreRobots: true})
	start := time.Now()
	for i := 0; i < 4; i++ {
		if _, err := c.Get(context.Background(), srv.URL+"/a"); err != nil {
			t.Fatal(err)
		}
	}
	if el := time.Since(start); el < 180*time.Millisecond {
		t.Fatalf("4 requests took %v, want >= 180ms", el)
	}
}

func TestDiskCacheAndRevalidation(t *testing.T) {
	var hits, notMod atomic.Int32
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			notMod.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Write([]byte("payload"))
	})
	dir := t.TempDir()
	c := New(Options{CacheDir: dir, DefaultInterval: time.Millisecond, IgnoreRobots: true})
	ctx := context.Background()
	r1, err := c.Get(ctx, srv.URL+"/feed")
	if err != nil || r1.FromCache {
		t.Fatalf("first: %v %v", err, r1)
	}
	r2, err := c.Get(ctx, srv.URL+"/feed")
	if err != nil || !r2.FromCache || string(r2.Body) != "payload" || hits.Load() != 1 {
		t.Fatalf("second should be fresh cache hit: %v hits=%d", err, hits.Load())
	}
	r3, err := c.Get(ctx, srv.URL+"/feed", WithTTL(0))
	if err != nil || string(r3.Body) != "payload" || notMod.Load() != 1 {
		t.Fatalf("revalidation: %v notMod=%d", err, notMod.Load())
	}
	// A fresh client reuses the on-disk cache.
	c2 := New(Options{CacheDir: dir, IgnoreRobots: true})
	r4, err := c2.Get(ctx, srv.URL+"/feed")
	if err != nil || !r4.FromCache {
		t.Fatalf("disk reuse: %v", err)
	}
	if n, err := c2.PruneCache(-time.Hour); err != nil || n != 1 {
		t.Fatalf("prune: n=%d err=%v", n, err)
	}
}
