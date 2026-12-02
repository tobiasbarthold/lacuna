package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

func withTTL(d time.Duration) httpx.Option { return httpx.WithTTL(d) }

// getJSON fetches url through the polite client and decodes the JSON body into v.
func getJSON(ctx context.Context, env Env, url string, v any, opts ...httpx.Option) error {
	opts = append([]httpx.Option{httpx.WithHeader("Accept", "application/json")}, opts...)
	resp, err := env.HTTP.Get(ctx, url, opts...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp.Body, v); err != nil {
		return fmt.Errorf("decode %s: %w", url, err)
	}
	return nil
}

// daysBetween lists UTC dates (YYYY-MM-DD) from since to now inclusive, newest first, at most max.
func daysBetween(since, now time.Time, max int) []string {
	var out []string
	d := now.UTC().Truncate(24 * time.Hour)
	for i := 0; i < max && !d.Before(since.UTC().Truncate(24*time.Hour)); i++ {
		out = append(out, d.Format("2006-01-02"))
		d = d.AddDate(0, 0, -1)
	}
	return out
}
