// Package catalog builds Lacuna's open-problem catalog: one Source per public catalog
// (lefttosolve, formal-conjectures, erdosproblems, Wikipedia lists, Open Problem Garden)
// plus open questions extracted from papers, merged into canonical problems.
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Source is one open-problem catalog. Records it returns are source-local problems
// (id prefixed per source, e.g. lts:, fc:, erdos:, wiki:, opg:, paper:); Crawl merges them.
type Source interface {
	// Name is the stable identifier used in problem_records.source, meta and --sources.
	Name() string
	// Snapshot reports whether Fetch returns the source's complete catalog (records the
	// source no longer lists are removed) or only new records (incremental, upserted).
	Snapshot() bool
	// Fetch returns the source's records.
	Fetch(ctx context.Context) ([]model.Problem, error)
}

// Env carries shared dependencies for sources.
type Env struct {
	HTTP *httpx.Client
	Now  func() time.Time // defaults to time.Now
	Logf func(format string, args ...any)
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e Env) logf(format string, args ...any) {
	if e.Logf != nil {
		e.Logf(format, args...)
	}
}

// PartialError reports that a source returned records but some requests failed.
type PartialError struct {
	Source string
	Errs   []error
}

func (e *PartialError) Error() string {
	msgs := make([]string, 0, len(e.Errs))
	for i, err := range e.Errs {
		if i == 3 {
			msgs = append(msgs, fmt.Sprintf("… %d more", len(e.Errs)-3))
			break
		}
		msgs = append(msgs, err.Error())
	}
	return fmt.Sprintf("%s: %d request(s) failed: %s", e.Source, len(e.Errs), strings.Join(msgs, "; "))
}

// All returns the catalog sources that need only the network, in a stable order.
// The paper-questions source needs feed items and is built by the caller (NewPaperQuestions).
func All(env Env) []Source {
	return []Source{
		NewLeftToSolve(env),
		NewFormalConjectures(env),
		NewErdos(env),
		NewWikipedia(env),
		NewOPG(env),
	}
}

// Names returns the names of the network catalog sources plus paper-questions.
func Names() []string {
	var out []string
	for _, s := range All(Env{}) {
		out = append(out, s.Name())
	}
	return append(out, PaperQuestionsName)
}

// Select filters sources by comma-separated names; empty or "all" selects all.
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
			return nil, fmt.Errorf("unknown catalog source %q (known: %s)", n, strings.Join(known, ", "))
		}
		seen[n] = true
		out = append(out, s)
	}
	return out, nil
}

// HostIntervals are the per-host request spacings for catalog crawls. lefttosolve asks
// for "one request every few seconds at most"; Open Problem Garden's robots.txt sets
// Crawl-Delay 10 (httpx applies it on top of these).
func HostIntervals() map[string]time.Duration {
	return map[string]time.Duration{
		"lefttosolve.com":           3 * time.Second,
		"codeload.github.com":       2 * time.Second,
		"raw.githubusercontent.com": time.Second,
		"en.wikipedia.org":          time.Second,
		"wikimedia.org":             200 * time.Millisecond,
		"www.openproblemgarden.org": 10 * time.Second,
	}
}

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

// dedupeRecords keeps the first record per id.
func dedupeRecords(ps []model.Problem) []model.Problem {
	seen := make(map[string]bool, len(ps))
	out := ps[:0]
	for _, p := range ps {
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	return out
}
