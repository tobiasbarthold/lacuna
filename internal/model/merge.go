package model

import (
	"sort"
	"strings"
)

// IDPriority ranks canonical id schemes: when two records of the same thing merge,
// the id with the higher priority becomes the canonical key.
func IDPriority(id string) int {
	switch {
	case strings.HasPrefix(id, "arxiv:"):
		return 6
	case strings.HasPrefix(id, "gh:"):
		return 5
	case strings.HasPrefix(id, "hf:"):
		return 4
	case strings.HasPrefix(id, "inspire:"):
		return 3
	case strings.HasPrefix(id, "mo:"):
		return 3
	case strings.HasPrefix(id, "url:"):
		return 1
	}
	return 2
}

// IsStrongID reports whether id identifies a work unambiguously by itself
// (two different strong ids are never the same thing).
func IsStrongID(id string) bool {
	return IDPriority(id) >= 4
}

// Merge folds o into it. it keeps its ID; the caller decides the canonical id.
// Rules: text fields keep the first non-empty value except that a longer summary
// wins; kind with the higher rank wins; earliest publish time wins; fields, tags,
// authors, sources and aliases are unioned; signals are unioned with o's values
// overriding it's for the same name (o is the newer observation).
func (it *Item) Merge(o Item) {
	if it.Title == "" {
		it.Title = o.Title
	}
	if len(o.Summary) > len(it.Summary) {
		it.Summary = o.Summary
	}
	if KindRank(o.Kind) > KindRank(it.Kind) {
		it.Kind = o.Kind
		if o.URL != "" {
			it.URL = o.URL // the primary kind's URL is the better landing page
		}
		if o.Title != "" {
			it.Title = o.Title
		}
	}
	if it.URL == "" {
		it.URL = o.URL
	}
	if !o.PublishedAt.IsZero() && (it.PublishedAt.IsZero() || o.PublishedAt.Before(it.PublishedAt)) {
		it.PublishedAt = o.PublishedAt
	}
	it.Fields = NormalizeFields(append(append([]Field{}, it.Fields...), o.Fields...))
	it.Tags = unionStrings(it.Tags, o.Tags)
	if len(it.Authors) == 0 {
		it.Authors = o.Authors
	}
	if it.License == LicenseUnknown {
		it.License = o.License
	}
	it.Sources = unionSources(it.Sources, o.Sources)
	for k, v := range o.Signals {
		it.SetSignal(k, v)
	}
	aliases := append(append([]string{}, it.Aliases...), o.Aliases...)
	if o.ID != "" && o.ID != it.ID {
		aliases = append(aliases, o.ID)
	}
	it.Aliases = removeString(unionStrings(nil, aliases), it.ID)
}

func unionStrings(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func removeString(xs []string, s string) []string {
	out := xs[:0]
	for _, x := range xs {
		if x != s {
			out = append(out, x)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func unionSources(a, b []SourceRef) []SourceRef {
	type key struct{ s, r string }
	idx := map[key]int{}
	var out []SourceRef
	for _, s := range append(append([]SourceRef{}, a...), b...) {
		k := key{s.Source, s.Ref}
		if i, ok := idx[k]; ok {
			if !s.SeenAt.IsZero() && (out[i].SeenAt.IsZero() || s.SeenAt.Before(out[i].SeenAt)) {
				out[i].SeenAt = s.SeenAt
			}
			continue
		}
		idx[k] = len(out)
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Ref < out[j].Ref
	})
	return out
}
