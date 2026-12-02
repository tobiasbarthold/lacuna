// Package httpx is the one HTTP client every Lacuna crawler uses. It identifies
// itself with a User-Agent, rate-limits per host, retries with backoff on 429/5xx,
// respects robots.txt and keeps an on-disk response cache with conditional requests.
package httpx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/version"
)

// Options configures a Client. Zero values pick polite defaults.
type Options struct {
	UserAgent       string                   // default version.UserAgent()
	CacheDir        string                   // on-disk cache; "" disables caching
	DefaultTTL      time.Duration            // freshness of cached responses (default 10m)
	DefaultInterval time.Duration            // min gap between requests to one host (default 1s)
	HostIntervals   map[string]time.Duration // per-host overrides of DefaultInterval
	MaxRetries      int                      // retries on 429/5xx/network errors (default 4)
	MaxBackoff      time.Duration            // cap for one backoff sleep (default 2m)
	MaxBodyBytes    int64                    // response size cap (default 32 MiB)
	IgnoreRobots    bool                     // only for tests against local servers
	HTTP            *http.Client             // default: 60s timeout
	Logf            func(format string, args ...any)
}

// Client is safe for concurrent use.
type Client struct {
	opt Options

	mu       sync.Mutex
	next     map[string]time.Time // host -> earliest time the next request may start
	robots   map[string]*robots
	robotsMu map[string]*sync.Mutex
}

// New returns a Client with defaults filled in.
func New(opt Options) *Client {
	if opt.UserAgent == "" {
		opt.UserAgent = version.UserAgent()
	}
	if opt.DefaultTTL == 0 {
		opt.DefaultTTL = 10 * time.Minute
	}
	if opt.DefaultInterval == 0 {
		opt.DefaultInterval = time.Second
	}
	if opt.MaxRetries == 0 {
		opt.MaxRetries = 4
	}
	if opt.MaxBackoff == 0 {
		opt.MaxBackoff = 2 * time.Minute
	}
	if opt.MaxBodyBytes == 0 {
		opt.MaxBodyBytes = 32 << 20
	}
	if opt.HTTP == nil {
		opt.HTTP = &http.Client{Timeout: 60 * time.Second}
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	return &Client{
		opt:      opt,
		next:     map[string]time.Time{},
		robots:   map[string]*robots{},
		robotsMu: map[string]*sync.Mutex{},
	}
}

// UserAgent returns the User-Agent the client sends.
func (c *Client) UserAgent() string { return c.opt.UserAgent }

// Request options.
type reqOpts struct {
	header     http.Header
	ttl        time.Duration
	noCache    bool
	idempotent bool
}

// Option customizes a single request.
type Option func(*reqOpts)

// WithHeader adds a request header (e.g. Accept, Authorization). Headers are not cached.
func WithHeader(k, v string) Option {
	return func(o *reqOpts) {
		if o.header == nil {
			o.header = http.Header{}
		}
		o.header.Set(k, v)
	}
}

// WithTTL overrides how long a cached response is served without revalidation.
func WithTTL(d time.Duration) Option { return func(o *reqOpts) { o.ttl = d } }

// NoCache bypasses the disk cache for this request.
func NoCache() Option { return func(o *reqOpts) { o.noCache = true } }

// Idempotent marks a POST/PATCH request as safe to repeat (a poll or a read-only query), so
// Do retries it like PUT/DELETE after network errors and 5xx responses.
func Idempotent() Option { return func(o *reqOpts) { o.idempotent = true } }

// Response is a fully read HTTP response.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	FromCache  bool
	URL        string
}

// StatusError is returned for non-2xx final responses.
type StatusError struct {
	URL    string
	Code   int
	Body   string
	Method string // "" means GET
}

func (e *StatusError) Error() string {
	m := e.Method
	if m == "" {
		m = http.MethodGet
	}
	return fmt.Sprintf("%s %s: HTTP %d %s", m, e.URL, e.Code, e.Body)
}

// ErrRobotsDisallowed is returned when robots.txt forbids the URL.
var ErrRobotsDisallowed = errors.New("disallowed by robots.txt")

// Get fetches rawURL politely and returns the body of a 2xx response.
func (c *Client) Get(ctx context.Context, rawURL string, opts ...Option) (*Response, error) {
	var o reqOpts
	o.ttl = c.opt.DefaultTTL
	for _, f := range opts {
		f(&o)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("httpx: unsupported scheme in %q", rawURL)
	}
	if !c.opt.IgnoreRobots {
		ok, err := c.robotsAllowed(ctx, u)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("GET %s: %w", rawURL, ErrRobotsDisallowed)
		}
	}
	return c.get(ctx, u, o)
}

func (c *Client) get(ctx context.Context, u *url.URL, o reqOpts) (*Response, error) {
	rawURL := u.String()
	var cached *cacheEntry
	if c.opt.CacheDir != "" && !o.noCache {
		cached = c.loadCache(rawURL)
		if cached != nil && time.Since(cached.StoredAt) < o.ttl {
			return cached.response(rawURL), nil
		}
	}
	var lastErr error
	for attempt := 0; attempt <= c.opt.MaxRetries; attempt++ {
		if err := c.wait(ctx, u.Host); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		for k, vs := range o.header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		req.Header.Set("User-Agent", c.opt.UserAgent)
		if cached != nil {
			if cached.ETag != "" {
				req.Header.Set("If-None-Match", cached.ETag)
			}
			if cached.LastModified != "" {
				req.Header.Set("If-Modified-Since", cached.LastModified)
			}
		}
		resp, err := c.opt.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			if !c.backoff(ctx, u.Host, attempt, 0) {
				break
			}
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, c.opt.MaxBodyBytes+1))
		resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			if !c.backoff(ctx, u.Host, attempt, 0) {
				break
			}
			continue
		}
		if int64(len(body)) > c.opt.MaxBodyBytes {
			return nil, fmt.Errorf("GET %s: body larger than %d bytes", rawURL, c.opt.MaxBodyBytes)
		}
		switch {
		case resp.StatusCode == http.StatusNotModified && cached != nil:
			cached.StoredAt = time.Now()
			c.storeCache(rawURL, cached, nil)
			return cached.response(rawURL), nil
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			if c.opt.CacheDir != "" && !o.noCache {
				e := &cacheEntry{URL: rawURL, StoredAt: time.Now(), Status: resp.StatusCode,
					ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"),
					ContentType: resp.Header.Get("Content-Type")}
				c.storeCache(rawURL, e, body)
			}
			return &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: body, URL: rawURL}, nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			lastErr = &StatusError{URL: rawURL, Code: resp.StatusCode, Body: snippet(body)}
			ra := parseRetryAfter(resp.Header.Get("Retry-After"))
			c.opt.Logf("httpx: %s -> %d, backing off (attempt %d)", rawURL, resp.StatusCode, attempt+1)
			if !c.backoff(ctx, u.Host, attempt, ra) {
				return nil, lastErr
			}
			continue
		default:
			return nil, &StatusError{URL: rawURL, Code: resp.StatusCode, Body: snippet(body)}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, fmt.Errorf("GET %s: giving up after %d attempts: %w", rawURL, c.opt.MaxRetries+1, lastErr)
}

func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// interval returns the minimum spacing between requests to host.
func (c *Client) interval(host string) time.Duration {
	if d, ok := c.opt.HostIntervals[host]; ok {
		return d
	}
	return c.opt.DefaultInterval
}

// wait blocks until a request to host may start, reserving the slot.
func (c *Client) wait(ctx context.Context, host string) error {
	c.mu.Lock()
	now := time.Now()
	start := c.next[host]
	if start.Before(now) {
		start = now
	}
	iv := c.interval(host)
	if r := c.robots[host]; r != nil && r.crawlDelay > iv {
		iv = min(r.crawlDelay, 30*time.Second)
	}
	c.next[host] = start.Add(iv)
	c.mu.Unlock()
	return sleepCtx(ctx, time.Until(start))
}

// Penalize pushes the next allowed request to host at least d into the future
// (used for API-level hints such as StackExchange's "backoff" field).
func (c *Client) Penalize(host string, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := time.Now().Add(d)
	if c.next[host].Before(t) {
		c.next[host] = t
	}
}

// backoff sleeps before retry attempt+1. It returns false if no retry should happen.
func (c *Client) backoff(ctx context.Context, host string, attempt int, retryAfter time.Duration) bool {
	if attempt >= c.opt.MaxRetries {
		return false
	}
	d := retryAfter
	if d <= 0 {
		base := 2 * time.Second << attempt
		d = base/2 + time.Duration(rand.Int64N(int64(base)))
	}
	if d > c.opt.MaxBackoff {
		if retryAfter > 0 {
			return false // the server asks for a longer pause than we are willing to wait now
		}
		d = c.opt.MaxBackoff
	}
	c.Penalize(host, d)
	return ctx.Err() == nil
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// robotsAllowed checks (and lazily fetches) robots.txt for u's host.
func (c *Client) robotsAllowed(ctx context.Context, u *url.URL) (bool, error) {
	host := u.Host
	c.mu.Lock()
	m := c.robotsMu[host]
	if m == nil {
		m = &sync.Mutex{}
		c.robotsMu[host] = m
	}
	c.mu.Unlock()
	m.Lock()
	defer m.Unlock()
	c.mu.Lock()
	r, ok := c.robots[host]
	c.mu.Unlock()
	if !ok {
		ru := &url.URL{Scheme: u.Scheme, Host: host, Path: "/robots.txt"}
		resp, err := c.get(ctx, ru, reqOpts{ttl: 24 * time.Hour})
		var se *StatusError
		switch {
		case err == nil:
			r = parseRobots(resp.Body, "lacuna")
		case errors.As(err, &se) && se.Code >= 400 && se.Code < 500:
			r = &robots{} // RFC 9309: unavailable robots.txt (4xx) means no restrictions
		default:
			return false, fmt.Errorf("robots.txt for %s unreachable: %w", host, err)
		}
		c.mu.Lock()
		c.robots[host] = r
		c.mu.Unlock()
	}
	p := u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return r.allowed(p), nil
}

// ---- disk cache ----

type cacheEntry struct {
	URL          string    `json:"url"`
	StoredAt     time.Time `json:"stored_at"`
	Status       int       `json:"status"`
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"last_modified,omitempty"`
	ContentType  string    `json:"content_type,omitempty"`
	body         []byte
}

func (e *cacheEntry) response(u string) *Response {
	h := http.Header{}
	if e.ContentType != "" {
		h.Set("Content-Type", e.ContentType)
	}
	return &Response{StatusCode: e.Status, Header: h, Body: e.body, FromCache: true, URL: u}
}

func (c *Client) cachePath(rawURL string) string {
	sum := sha256.Sum256([]byte(rawURL))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(c.opt.CacheDir, h[:2], h)
}

func (c *Client) loadCache(rawURL string) *cacheEntry {
	p := c.cachePath(rawURL)
	mb, err := os.ReadFile(p + ".json")
	if err != nil {
		return nil
	}
	var e cacheEntry
	if json.Unmarshal(mb, &e) != nil || e.URL != rawURL {
		return nil
	}
	body, err := os.ReadFile(p + ".body")
	if err != nil {
		return nil
	}
	e.body = body
	return &e
}

// storeCache writes the entry; body nil keeps the existing body file.
func (c *Client) storeCache(rawURL string, e *cacheEntry, body []byte) {
	p := c.cachePath(rawURL)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		c.opt.Logf("httpx: cache: %v", err)
		return
	}
	if body != nil {
		if err := writeAtomic(p+".body", body); err != nil {
			c.opt.Logf("httpx: cache: %v", err)
			return
		}
		e.body = body
	}
	mb, _ := json.Marshal(e)
	if err := writeAtomic(p+".json", mb); err != nil {
		c.opt.Logf("httpx: cache: %v", err)
	}
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), path)
}

// PruneCache deletes cache entries older than maxAge and returns how many were removed.
func (c *Client) PruneCache(maxAge time.Duration) (int, error) {
	if c.opt.CacheDir == "" {
		return 0, nil
	}
	cutoff := time.Now().Add(-maxAge)
	n := 0
	err := filepath.WalkDir(c.opt.CacheDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().Before(cutoff) {
			if os.Remove(p) == nil && strings.HasSuffix(p, ".json") {
				n++
			}
		}
		return nil
	})
	return n, err
}

// DefaultLogger logs to the standard logger.
func DefaultLogger(format string, args ...any) { log.Printf(format, args...) }
