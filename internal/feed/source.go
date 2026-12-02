// Package feed fetches new developments in AI, mathematics and physics from public,
// keyless sources, normalizes them into model.Items and merges duplicates across sources.
package feed

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Source is one feed source.
type Source interface {
	// Name is the stable identifier used in item_sources, meta and --sources.
	Name() string
	// Fields lists the research fields the source can produce.
	Fields() []model.Field
	// Fetch returns items published (or updated) after since. Sources may return
	// somewhat older items to refresh their signals.
	Fetch(ctx context.Context, since time.Time) ([]model.Item, error)
}

// Env carries shared dependencies for sources.
type Env struct {
	HTTP        *httpx.Client
	GitHubToken string           // optional; raises the GitHub search rate limit
	Now         func() time.Time // defaults to time.Now
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

// All returns every source in a stable order.
func All(env Env) []Source {
	return []Source{
		NewArxiv(env),
		NewHFPapers(env),
		NewHFModels(env),
		NewHN(env),
		NewGitHubSearch(env),
		NewGitHubTrending(env),
		NewQuanta(env),
		NewMathOverflow(env),
		NewInspire(env),
		NewLabs(env),
	}
}

// Select filters sources by comma-separated names; empty selects all.
func Select(all []Source, names string) ([]Source, error) {
	names = strings.TrimSpace(names)
	if names == "" || names == "all" {
		return all, nil
	}
	byName := map[string]Source{}
	var known []string
	for _, s := range all {
		byName[s.Name()] = s
		known = append(known, s.Name())
	}
	sort.Strings(known)
	var out []Source
	seen := map[string]bool{}
	for _, n := range strings.Split(names, ",") {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		s, ok := byName[n]
		if !ok {
			return nil, fmt.Errorf("unknown source %q (known: %s)", n, strings.Join(known, ", "))
		}
		seen[n] = true
		out = append(out, s)
	}
	return out, nil
}

// HostIntervals are the per-host request spacings used for real crawls
// (arXiv asks for one request every 3 s; unauthenticated GitHub search allows 10/min).
func HostIntervals(githubToken bool) map[string]time.Duration {
	gh := 7 * time.Second
	if githubToken {
		gh = 2500 * time.Millisecond // 30/min authenticated search limit
	}
	return map[string]time.Duration{
		"rss.arxiv.org":          3 * time.Second,
		"api.github.com":         gh,
		"github.com":             3 * time.Second,
		"api.stackexchange.com":  2 * time.Second,
		"hn.algolia.com":         time.Second,
		"inspirehep.net":         time.Second,
		"huggingface.co":         time.Second,
		"www.quantamagazine.org": 2 * time.Second,
	}
}

// fieldsOf converts field names to a normalized slice.
func fieldsOf(fs ...model.Field) []model.Field { return model.NormalizeFields(fs) }
