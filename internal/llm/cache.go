package llm

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Cached wraps a backend with the llm_cache table of the user DB: identical requests
// (backend, model, prompts, options) are answered from the cache. Failures are not cached.
type Cached struct {
	Backend
	DB  *sql.DB
	TTL time.Duration // 0 = forever
	Now func() time.Time
}

// CacheKey is the cache key of a request for backend name.
func CacheKey(name string, r Request) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1\x00%s\x00%s\x00%s\x00%t\x00%d\x00%g\x00%s", name, r.System, r.Prompt, r.JSON, r.MaxTokens, r.Temp, r.Schema)
	return hex.EncodeToString(h.Sum(nil))
}

func (c *Cached) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Complete implements Backend.
func (c *Cached) Complete(ctx context.Context, r Request) (string, error) {
	if c.DB == nil {
		return c.Backend.Complete(ctx, r)
	}
	name := c.Backend.Name()
	key := CacheKey(name, r)
	var resp string
	var at int64
	err := c.DB.QueryRowContext(ctx, `SELECT response, created_at FROM llm_cache WHERE key = ?`, key).Scan(&resp, &at)
	if err == nil && (c.TTL <= 0 || c.now().Sub(time.Unix(at, 0)) < c.TTL) {
		return resp, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("llm cache: %w", err)
	}
	resp, err = c.Backend.Complete(ctx, r)
	if err != nil {
		return "", err
	}
	kind, model, _ := strings.Cut(name, ":")
	_, _ = c.DB.ExecContext(ctx, `INSERT INTO llm_cache(key, backend, model, response, created_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET response = excluded.response, created_at = excluded.created_at`,
		key, kind, model, resp, c.now().Unix())
	return resp, nil
}

// Pref keys in the user DB's prefs table.
const (
	PrefBackend = "llm"     // spec, e.g. ollama:qwen3:4b
	PrefURL     = "llm_url" // base URL
)

// FromPrefs reads the backend choice saved in the user DB (prefs table). The opencode binary
// and API keys are never read from prefs (only flags/env), so the web UI cannot make Lacuna
// run another program or send keys elsewhere.
func FromPrefs(ctx context.Context, db *sql.DB) (Config, error) {
	var c Config
	if db == nil {
		return c, nil
	}
	get := func(k string) (string, error) {
		var v string
		err := db.QueryRowContext(ctx, `SELECT value FROM prefs WHERE key = ?`, k).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return v, err
	}
	spec, err := get(PrefBackend)
	if err != nil {
		return c, err
	}
	if spec == "" {
		return c, nil
	}
	if c, err = ParseSpec(spec); err != nil {
		return c, fmt.Errorf("pref %s: %w", PrefBackend, err)
	}
	if c.URL, err = get(PrefURL); err != nil {
		return c, err
	}
	return c, nil
}

// SavePrefs stores the backend choice (spec and URL) in the prefs table; a disabled config
// deletes both keys.
func SavePrefs(ctx context.Context, db *sql.DB, c Config) error {
	set := func(k, v string) error {
		if v == "" {
			_, err := db.ExecContext(ctx, `DELETE FROM prefs WHERE key = ?`, k)
			return err
		}
		_, err := db.ExecContext(ctx, `INSERT INTO prefs(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v)
		return err
	}
	spec, url := c.Spec(), c.URL
	if !c.Enabled() {
		spec, url = "", ""
	}
	if err := set(PrefBackend, spec); err != nil {
		return err
	}
	return set(PrefURL, url)
}
