// Package model holds Lacuna's domain types shared by all packages.
package model

import (
	"sort"
	"time"
)

// Field is a research field. Lacuna covers exactly AI, mathematics and physics.
type Field string

const (
	FieldAI      Field = "ai"
	FieldMath    Field = "math"
	FieldPhysics Field = "physics"
)

// AllFields lists every supported field in canonical order.
var AllFields = []Field{FieldAI, FieldMath, FieldPhysics}

// ParseField returns the field for s and whether it is valid.
func ParseField(s string) (Field, bool) {
	switch Field(s) {
	case FieldAI, FieldMath, FieldPhysics:
		return Field(s), true
	}
	return "", false
}

// Kind is the type of a feed item.
type Kind string

const (
	KindPaper    Kind = "paper"
	KindRepo     Kind = "repo"
	KindModel    Kind = "model"
	KindPost     Kind = "post"
	KindArticle  Kind = "article"
	KindQuestion Kind = "question"
)

// kindRank orders kinds by how "primary" they are when two items merge:
// a paper beats a repo beats a model beats an article/post/question.
var kindRank = map[Kind]int{KindPaper: 6, KindRepo: 5, KindModel: 4, KindArticle: 3, KindQuestion: 2, KindPost: 1}

// KindRank returns the merge priority of k (higher wins).
func KindRank(k Kind) int { return kindRank[k] }

// License identifiers (SPDX where one exists) used for items and problems.
type License string

const (
	LicenseUnknown       License = ""
	LicenseArxivNonExcl  License = "arxiv-nonexclusive-distrib-1.0"
	LicenseCC0           License = "CC0-1.0"
	LicenseCCBY          License = "CC-BY-4.0"
	LicenseCCBYSA        License = "CC-BY-SA-4.0"
	LicenseCCBYSA3       License = "CC-BY-SA-3.0"
	LicenseApache2       License = "Apache-2.0"
	LicenseMIT           License = "MIT"
	LicenseMetadataOnly  License = "metadata-only" // title/link/short summary under fair use, content stays at source
	LicenseLinkOnly      License = "link-only"     // only a link is stored
	LicenseStackExchange License = "CC-BY-SA-4.0"  // StackExchange user content
)

// SourceRef records one occurrence of an item at a source.
type SourceRef struct {
	Source string    `json:"source"`
	Ref    string    `json:"ref"` // source-specific id or URL
	SeenAt time.Time `json:"seen_at"`
}

// Signal is one observed popularity/impact value for an item at a point in time.
type Signal struct {
	ItemID     string    `json:"item_id"`
	Name       string    `json:"name"` // e.g. hn_points, gh_stars, hf_likes, hf_downloads, hf_upvotes, citations
	Value      float64   `json:"value"`
	ObservedAt time.Time `json:"observed_at"`
}

// Item is a feed entry: a paper, repo, model, blog post, article or question.
type Item struct {
	ID          string             `json:"id"` // canonical key: arxiv:<id>, gh:owner/repo, hf:model/<id>, url:<sha1>, mo:<n>, inspire:<n>
	Kind        Kind               `json:"kind"`
	Title       string             `json:"title"`
	Summary     string             `json:"summary"`
	URL         string             `json:"url"`
	PublishedAt time.Time          `json:"published_at"`
	Fields      []Field            `json:"fields"`
	Tags        []string           `json:"tags"`
	Authors     []string           `json:"authors,omitempty"`
	License     License            `json:"license"`
	Sources     []SourceRef        `json:"sources"`
	Signals     map[string]float64 `json:"signals"`
	// Aliases are other canonical keys this item is known under (e.g. the url:<sha1>
	// of a blog post that turned out to be an arXiv paper). Used for dedupe only.
	Aliases []string `json:"aliases,omitempty"`
}

// HasField reports whether the item belongs to field f.
func (it *Item) HasField(f Field) bool {
	for _, x := range it.Fields {
		if x == f {
			return true
		}
	}
	return false
}

// SourceNames returns the sorted, unique source names that reported the item.
func (it *Item) SourceNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range it.Sources {
		if !seen[s.Source] {
			seen[s.Source] = true
			out = append(out, s.Source)
		}
	}
	sort.Strings(out)
	return out
}

// SetSignal sets a signal value, allocating the map when needed.
func (it *Item) SetSignal(name string, v float64) {
	if it.Signals == nil {
		it.Signals = map[string]float64{}
	}
	it.Signals[name] = v
}

// NormalizeFields sorts and de-duplicates fields in canonical order.
func NormalizeFields(fs []Field) []Field {
	has := map[Field]bool{}
	for _, f := range fs {
		has[f] = true
	}
	var out []Field
	for _, f := range AllFields {
		if has[f] {
			out = append(out, f)
		}
	}
	return out
}

// ProblemStatus is the state of an open problem.
type ProblemStatus string

const (
	StatusOpen    ProblemStatus = "open"
	StatusSolved  ProblemStatus = "solved"
	StatusPartial ProblemStatus = "partial"
	StatusUnknown ProblemStatus = "unknown"
)

// Problem is an entry in the open-problem catalog.
type Problem struct {
	ID          string         `json:"id"` // lts:<id>, fc:<lean name>, erdos:<n>, wiki:<page>#<anchor>, paper:<arxiv>#q<n>
	Title       string         `json:"title"`
	Statement   string         `json:"statement"`
	Fields      []Field        `json:"fields"`
	Tags        []string       `json:"tags,omitempty"`
	Status      ProblemStatus  `json:"status"`
	Source      string         `json:"source"`
	SourceURL   string         `json:"source_url"`
	License     License        `json:"license"`
	Attribution string         `json:"attribution"`
	Prize       string         `json:"prize,omitempty"`     // as stated by the source, e.g. "$500"
	PrizeUSD    float64        `json:"prize_usd,omitempty"` // parsed amount, 0 if none/unknown
	Difficulty  string         `json:"difficulty,omitempty"`
	LeanName    string         `json:"lean_name,omitempty"`
	Meta        map[string]any `json:"meta,omitempty"`
	UpdatedAt   time.Time      `json:"updated_at"`
	// Refs lists every source record merged into this problem (one per source entry),
	// each with its own license and attribution. Aliases are the merged records' ids.
	Refs    []ProblemRef `json:"refs,omitempty"`
	Aliases []string     `json:"aliases,omitempty"`
}

// ProblemRef is one source's record of a problem (a catalog entry before merging).
type ProblemRef struct {
	ID          string  `json:"id"` // the record's own problem id, e.g. lts:Erdos20.erdos_20
	Source      string  `json:"source"`
	URL         string  `json:"url"`
	License     License `json:"license"`
	Attribution string  `json:"attribution"`
}

// SetMeta sets a meta value, allocating the map when needed.
func (p *Problem) SetMeta(k string, v any) {
	if p.Meta == nil {
		p.Meta = map[string]any{}
	}
	p.Meta[k] = v
}

// EdgeType is the relation between two nodes (items or problems).
type EdgeType string

const (
	EdgeRelated   EdgeType = "related"
	EdgeDependsOn EdgeType = "depends_on"
	EdgeImplies   EdgeType = "implies"
	EdgeMentions  EdgeType = "mentions"
	EdgeAddresses EdgeType = "addresses"
)

// EdgeOrigin says how an edge was derived.
type EdgeOrigin string

const (
	OriginEmbed     EdgeOrigin = "embed"
	OriginLLM       EdgeOrigin = "llm"
	OriginCitation  EdgeOrigin = "citation"
	OriginCommunity EdgeOrigin = "community"
	// OriginSource: explicit structure in the problem's own source (formal-conjectures
	// variants/parts, nested Wikipedia list entries).
	OriginSource EdgeOrigin = "source"
)

// Edge links two nodes. Src/Dst are item or problem ids (prefix tells which).
type Edge struct {
	Src    string     `json:"src"`
	Dst    string     `json:"dst"`
	Type   EdgeType   `json:"type"`
	Weight float64    `json:"weight"`
	Origin EdgeOrigin `json:"origin"`
}

// Owner kinds used by vectors and scores.
const (
	OwnerItem    = "item"
	OwnerProblem = "problem"
)
