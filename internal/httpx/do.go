package httpx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Do sends a non-GET API request (POST/PUT/PATCH/DELETE) with the client's User-Agent,
// per-host rate limit and robots.txt check. It never caches. Idempotent methods (PUT, DELETE,
// and POST/PATCH marked with Idempotent) are retried on 429/5xx/network errors; other
// POST/PATCH requests only on 429 (the server refused them), because a lost response to a
// processed request would otherwise create duplicates (issues, reactions). A non-2xx final
// response is returned as *StatusError (with the body snippet) together with the Response,
// so callers can read API error JSON.
func (c *Client) Do(ctx context.Context, method, rawURL string, body []byte, opts ...Option) (*Response, error) {
	var o reqOpts
	for _, f := range opts {
		f(&o)
	}
	u, err := c.checkURL(ctx, method, rawURL)
	if err != nil {
		return nil, err
	}
	retryable := o.idempotent || (method != http.MethodPost && method != http.MethodPatch)
	var lastErr error
	for attempt := 0; attempt <= c.opt.MaxRetries; attempt++ {
		if err := c.wait(ctx, u.Host); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if body == nil {
			req.Body, req.ContentLength = nil, 0
		}
		for k, vs := range o.header {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		req.Header.Set("User-Agent", c.opt.UserAgent)
		resp, err := c.opt.HTTP.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = err
			if !retryable || !c.backoff(ctx, u.Host, attempt, 0) {
				break
			}
			continue
		}
		b, rerr := io.ReadAll(io.LimitReader(resp.Body, c.opt.MaxBodyBytes+1))
		resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			if !retryable || !c.backoff(ctx, u.Host, attempt, 0) {
				break
			}
			continue
		}
		if int64(len(b)) > c.opt.MaxBodyBytes {
			return nil, fmt.Errorf("%s %s: body larger than %d bytes", method, rawURL, c.opt.MaxBodyBytes)
		}
		r := &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: b, URL: rawURL}
		switch {
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return r, nil
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
			lastErr = &StatusError{URL: rawURL, Code: resp.StatusCode, Body: snippet(b), Method: method}
			if !retryable && resp.StatusCode != http.StatusTooManyRequests {
				return r, lastErr
			}
			c.opt.Logf("httpx: %s %s -> %d, backing off (attempt %d)", method, rawURL, resp.StatusCode, attempt+1)
			if !c.backoff(ctx, u.Host, attempt, parseRetryAfter(resp.Header.Get("Retry-After"))) {
				return r, lastErr
			}
			continue
		default:
			return r, &StatusError{URL: rawURL, Code: resp.StatusCode, Body: snippet(b), Method: method}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !retryable {
		return nil, fmt.Errorf("%s %s: %w (not retried: the request may have been processed)", method, rawURL, lastErr)
	}
	return nil, fmt.Errorf("%s %s: giving up after %d attempts: %w", method, rawURL, c.opt.MaxRetries+1, lastErr)
}

// DownloadFile streams a GET response body into dst (written to a temporary file next
// to dst and renamed on success), without the size cap and the whole-request timeout
// of Get (large release assets). It returns the number of bytes written. Redirects
// (e.g. GitHub's asset host) are followed; robots.txt is checked for rawURL's host.
func (c *Client) DownloadFile(ctx context.Context, rawURL, dst string, opts ...Option) (int64, error) {
	var o reqOpts
	for _, f := range opts {
		f(&o)
	}
	u, err := c.checkURL(ctx, http.MethodGet, rawURL)
	if err != nil {
		return 0, err
	}
	hc := *c.opt.HTTP
	hc.Timeout = 0 // the context bounds the download; a slow link must not abort a large asset
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	tmp := fmt.Sprintf("%s.%d.part", dst, time.Now().UnixNano())
	defer os.Remove(tmp)
	var lastErr error
	for attempt := 0; attempt <= c.opt.MaxRetries; attempt++ {
		if err := c.wait(ctx, u.Host); err != nil {
			return 0, err
		}
		n, retry, err := c.downloadOnce(ctx, &hc, rawURL, tmp, o)
		if err == nil {
			if err := os.Rename(tmp, dst); err != nil {
				return 0, err
			}
			return n, nil
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		lastErr = err
		if !retry || !c.backoff(ctx, u.Host, attempt, 0) {
			return 0, err
		}
		c.opt.Logf("httpx: download %s: %v, retrying (attempt %d)", rawURL, err, attempt+1)
	}
	return 0, fmt.Errorf("GET %s: giving up after %d attempts: %w", rawURL, c.opt.MaxRetries+1, lastErr)
}

func (c *Client) downloadOnce(ctx context.Context, hc *http.Client, rawURL, tmp string, o reqOpts) (n int64, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, false, err
	}
	for k, vs := range o.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("User-Agent", c.opt.UserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		se := &StatusError{URL: rawURL, Code: resp.StatusCode, Body: snippet(b)}
		return 0, resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500, se
	}
	f, err := os.Create(tmp)
	if err != nil {
		return 0, false, err
	}
	n, err = io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, true, err
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return 0, true, fmt.Errorf("GET %s: short body (%d of %d bytes)", rawURL, n, resp.ContentLength)
	}
	return n, false, nil
}

// checkURL parses rawURL, enforces http(s) and robots.txt.
func (c *Client) checkURL(ctx context.Context, method, rawURL string) (*url.URL, error) {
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
			return nil, fmt.Errorf("%s %s: %w", method, rawURL, ErrRobotsDisallowed)
		}
	}
	return u, nil
}
