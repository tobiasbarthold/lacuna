package contrib

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/catalog"
	"github.com/tobiasbarthold/lacuna/internal/feed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// DefaultRepo is the repository contributions go to.
const DefaultRepo = "tobiasbarthold/lacuna"

// Contribution is one accepted contribution as committed to contrib/<kind dir>/<issue>.json.
type Contribution struct {
	Kind      Kind      `json:"kind"`
	Issue     int       `json:"issue"`
	URL       string    `json:"url"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
	Test      bool      `json:"test,omitempty"` // issues labelled "test": validated and stored, never imported
	// Approval: the maintainer approval this version was accepted with (votes need none).
	Approval   *Approval   `json:"approval,omitempty"`
	Problem    *NewProblem `json:"problem,omitempty"`
	Link       *Link       `json:"link,omitempty"`
	Correction *Correction `json:"correction,omitempty"`
	Vote       *VoteTarget `json:"vote,omitempty"`
}

// NewProblem is a proposed catalog entry.
type NewProblem struct {
	Title     string   `json:"title"`
	Statement string   `json:"statement"`
	Fields    []string `json:"fields"`
	Status    string   `json:"status"`
	Source    string   `json:"source,omitempty"` // reference URL (paper, survey, page)
	Tags      []string `json:"tags,omitempty"`
	Prize     string   `json:"prize,omitempty"`
	Notes     string   `json:"notes,omitempty"`
}

// Link connects a paper to a problem.
type Link struct {
	Paper      string `json:"paper"` // canonical item id (arxiv:<id> or url:<sha1>)
	PaperURL   string `json:"paper_url"`
	PaperTitle string `json:"paper_title,omitempty"`
	Problem    string `json:"problem"` // problem id as given (resolved at import)
	Relation   string `json:"relation"`
	Evidence   string `json:"evidence,omitempty"`
}

// Correction fixes one attribute of a problem.
type Correction struct {
	Problem  string `json:"problem"`
	Field    string `json:"field"`
	Value    string `json:"value"`
	Evidence string `json:"evidence,omitempty"`
}

// VoteTarget is the problem or item an issue collects reactions for.
type VoteTarget struct {
	Kind string `json:"kind"` // problem | item
	ID   string `json:"id"`
}

// String renders "problem:<id>".
func (v VoteTarget) String() string { return v.Kind + ":" + v.ID }

// ParseTarget parses "problem:<id>" / "item:<id>" (also inside backticks).
func ParseTarget(s string) (VoteTarget, bool) {
	s = strings.Trim(strings.TrimSpace(s), "`")
	k, id, ok := strings.Cut(s, ":")
	if !ok || id == "" || (k != model.OwnerProblem && k != model.OwnerItem) {
		return VoteTarget{}, false
	}
	return VoteTarget{Kind: k, ID: strings.TrimSpace(id)}, true
}

// Issue is the part of a GitHub issue the bot needs.
type Issue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	State       string    `json:"state"`
	StateReason string    `json:"state_reason"`
	CreatedAt   time.Time `json:"created_at"`
	User        struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Reactions Reactions `json:"reactions"`
}

// LabelNames returns the issue's label names.
func (is Issue) LabelNames() []string {
	out := make([]string, len(is.Labels))
	for i, l := range is.Labels {
		out[i] = l.Name
	}
	return out
}

func (is Issue) hasLabel(l string) bool {
	for _, x := range is.Labels {
		if x.Name == l {
			return true
		}
	}
	return false
}

// Parse turns an issue into a contribution (no catalog checks yet). It returns ok=false
// for issues that are not contributions, and form errors for incomplete ones.
func Parse(is Issue) (c Contribution, ok bool, errs []string) {
	k, ok := DetectKind(is.Title, is.Body, is.LabelNames())
	if !ok {
		return c, false, nil
	}
	v := Values(k, is.Body)
	c = Contribution{Kind: k, Issue: is.Number, URL: is.HTMLURL, Author: is.User.Login, CreatedAt: is.CreatedAt.UTC(), Test: is.hasLabel(LabelTest)}
	need := func(id, what string) string {
		if strings.TrimSpace(v[id]) == "" {
			errs = append(errs, what+" is required.")
		}
		return strings.TrimSpace(v[id])
	}
	license := func() {
		if !checked(v["license"]) {
			errs = append(errs, "Please tick the license box (contributions are published under CC BY 4.0).")
		}
	}
	switch k {
	case KindProblem:
		p := &NewProblem{Title: oneLine(need("title", "Problem title")), Statement: need("statement", "Statement"),
			Status: strings.ToLower(strings.TrimSpace(v["status"])), Source: strings.TrimSpace(v["source"]),
			Tags: splitList(v["tags"]), Prize: oneLine(v["prize"]), Notes: strings.TrimSpace(v["notes"])}
		for _, f := range splitList(need("field", "Field")) {
			if !oneOf(f, FieldValues) {
				errs = append(errs, fmt.Sprintf("Field %q is not one of %s.", f, strings.Join(FieldValues, ", ")))
				continue
			}
			p.Fields = append(p.Fields, f)
		}
		if p.Status == "" {
			p.Status = "open"
		}
		if !oneOf(p.Status, StatusValues) {
			errs = append(errs, fmt.Sprintf("Status %q is not one of %s.", p.Status, strings.Join(StatusValues, ", ")))
		}
		if n := len([]rune(p.Title)); p.Title != "" && (n < 8 || n > 200) {
			errs = append(errs, "The title should be 8–200 characters.")
		}
		if n := len([]rune(p.Statement)); p.Statement != "" && n < 30 {
			errs = append(errs, "The statement is too short (at least 30 characters): state the problem precisely.")
		}
		if p.Source != "" && !isHTTPURL(p.Source) {
			errs = append(errs, "Source must be a URL (paper, survey or web page).")
		}
		license()
		c.Problem = p
	case KindLink:
		l := &Link{PaperURL: need("paper", "Paper"), PaperTitle: oneLine(v["paper_title"]), Problem: problemKey(need("problem", "Problem")),
			Relation: strings.ToLower(strings.TrimSpace(v["relation"])), Evidence: strings.TrimSpace(v["evidence"])}
		if l.PaperURL != "" {
			id, url, ok := PaperID(l.PaperURL)
			if !ok {
				errs = append(errs, "Paper must be an arXiv id (2401.01234), an arXiv/DOI URL or another http(s) URL.")
			}
			l.Paper, l.PaperURL = id, url
		}
		if l.Relation == "" {
			l.Relation = "addresses"
		}
		if !oneOf(l.Relation, RelationValues) {
			errs = append(errs, fmt.Sprintf("Relation %q is not one of %s.", l.Relation, strings.Join(RelationValues, ", ")))
		}
		license()
		c.Link = l
	case KindCorrection:
		co := &Correction{Problem: problemKey(need("problem", "Problem")), Field: strings.ToLower(strings.TrimSpace(need("field", "What is wrong"))),
			Value: need("value", "Correct value"), Evidence: strings.TrimSpace(v["evidence"])}
		co.Field = strings.ReplaceAll(co.Field, " ", "_")
		if co.Field == "field" || co.Field == "fields_(ai,_math,_physics)" {
			co.Field = "fields"
		}
		if co.Field != "" && !oneOf(co.Field, CorrectableField) {
			errs = append(errs, fmt.Sprintf("%q cannot be corrected; choose one of %s.", co.Field, strings.Join(CorrectableField, ", ")))
		}
		switch co.Field {
		case "status":
			co.Value = strings.ToLower(co.Value)
			if !oneOf(co.Value, StatusValues) {
				errs = append(errs, fmt.Sprintf("Status must be one of %s.", strings.Join(StatusValues, ", ")))
			}
		case "fields":
			fs := splitList(co.Value)
			for _, f := range fs {
				if !oneOf(f, FieldValues) {
					errs = append(errs, fmt.Sprintf("Field %q is not one of %s.", f, strings.Join(FieldValues, ", ")))
				}
			}
			co.Value = strings.Join(fs, ",")
		case "source_url":
			if !isHTTPURL(co.Value) {
				errs = append(errs, "The corrected source must be a URL.")
			}
		case "title", "prize":
			co.Value = oneLine(co.Value)
		}
		if co.Evidence == "" && co.Field == "status" {
			errs = append(errs, "A status change needs evidence (a link to the proof, paper or announcement).")
		}
		license()
		c.Correction = co
	case KindVote:
		t, ok := ParseTarget(need("target", "Target"))
		if !ok && v["target"] != "" {
			errs = append(errs, "Target must look like problem:<id> or item:<id>.")
		}
		c.Vote = &t
	}
	return c, true, errs
}

// problemKey accepts a problem id or a URL of the app/catalog that ends in one.
func problemKey(s string) string {
	s = strings.Trim(strings.TrimSpace(s), "`")
	if i := strings.Index(s, "/problems/"); i >= 0 {
		if u, err := url.PathUnescape(s[i+len("/problems/"):]); err == nil {
			s = u
		}
	}
	return s
}

// PaperID maps an arXiv id / arXiv URL / DOI / other URL to a canonical item id and URL.
func PaperID(s string) (id, canonicalURL string, ok bool) {
	s = strings.Trim(strings.TrimSpace(s), "<>`")
	if a, ok := feed.ArxivIDFromString(s); ok {
		return "arxiv:" + a, "https://arxiv.org/abs/" + a, true
	}
	if a, ok := feed.ArxivIDFromURL(s); ok {
		return "arxiv:" + a, "https://arxiv.org/abs/" + a, true
	}
	if strings.HasPrefix(strings.ToLower(s), "10.") && strings.Contains(s, "/") {
		s = "https://doi.org/" + s
	}
	if !isHTTPURL(s) {
		return "", "", false
	}
	return feed.KeyForURL(s), s, true
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && !strings.ContainsAny(s, " \n")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Path is where c lives under the contrib dir.
func (c Contribution) Path(dir string) string {
	return filepath.Join(dir, c.Kind.Dir(), strconv.Itoa(c.Issue)+".json")
}

// Save writes c as indented JSON (stable field order) and reports whether the file changed.
func (c Contribution) Save(dir string) (bool, error) {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return false, err
	}
	b = append(b, '\n')
	p := c.Path(dir)
	if old, err := os.ReadFile(p); err == nil && string(old) == string(b) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return false, err
	}
	return true, os.WriteFile(p, b, 0o644)
}

// Load reads every contribution under dir (sorted by kind, issue).
func Load(dir string) ([]Contribution, error) {
	var out []Contribution
	for _, k := range Kinds {
		entries, err := os.ReadDir(filepath.Join(dir, k.Dir()))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, k.Dir(), e.Name()))
			if err != nil {
				return nil, err
			}
			var c Contribution
			if err := json.Unmarshal(b, &c); err != nil {
				return nil, fmt.Errorf("%s/%s: %w", k.Dir(), e.Name(), err)
			}
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Issue < out[j].Issue
	})
	return out, nil
}

// Remove deletes the contribution file of issue n (any kind); it reports whether one existed.
func Remove(dir string, n int) (bool, error) {
	removed := false
	for _, k := range Kinds {
		p := filepath.Join(dir, k.Dir(), strconv.Itoa(n)+".json")
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !os.IsNotExist(err) {
			return removed, err
		}
	}
	return removed, nil
}

// Catalog is what validation needs from the snapshot database.
type Catalog interface {
	ResolveProblem(ctx context.Context, key string) (id string, ok bool, err error)
	ProblemField(ctx context.Context, id, field string) (string, error)
	SimilarProblems(ctx context.Context, title, sourceURL string) ([]Match, error)
	ItemExists(ctx context.Context, id string) (bool, error)
}

// Match is a catalog problem that looks like a proposed one.
type Match struct {
	ID, Title, Reason string
}

// StoreCatalog implements Catalog on a store.
type StoreCatalog struct{ St *store.Store }

// ResolveProblem maps an id or alias to the canonical problem id.
func (c StoreCatalog) ResolveProblem(ctx context.Context, key string) (string, bool, error) {
	return store.ResolveProblem(ctx, c.St.DB, key)
}

// ProblemField returns the current value of a correctable field (fields/tags as "a,b").
func (c StoreCatalog) ProblemField(ctx context.Context, id, field string) (string, error) {
	col, ok := correctionColumn[field]
	if !ok {
		return "", fmt.Errorf("unknown field %q", field)
	}
	var v string
	if err := c.St.DB.QueryRowContext(ctx, `SELECT `+col+` FROM problems WHERE id = ?`, id).Scan(&v); err != nil {
		return "", err
	}
	if field == "fields" || field == "tags" {
		var xs []string
		json.Unmarshal([]byte(v), &xs)
		return strings.Join(xs, ","), nil
	}
	return v, nil
}

// SimilarProblems finds catalog problems with the same title (catalog.SameTitle on FTS
// candidates) or the same source URL.
func (c StoreCatalog) SimilarProblems(ctx context.Context, title, sourceURL string) ([]Match, error) {
	var out []Match
	seen := map[string]bool{}
	words := significantWords(title)
	if len(words) > 0 {
		quoted := make([]string, len(words))
		for i, w := range words {
			quoted[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
		}
		rows, err := c.St.DB.QueryContext(ctx, `SELECT p.id, p.title FROM problems_fts f JOIN problems p ON p.rowid = f.rowid
			WHERE problems_fts MATCH ? ORDER BY bm25(problems_fts, 5.0, 1.0) LIMIT 100`, "title : ("+strings.Join(quoted, " OR ")+")")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, t string
			if err := rows.Scan(&id, &t); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[id] && (catalog.SameTitle(title, t) || sameWords(words, significantWords(t))) {
				seen[id] = true
				out = append(out, Match{ID: id, Title: t, Reason: "same title"})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if sourceURL != "" {
		canon := feed.CanonicalURL(sourceURL)
		rows, err := c.St.DB.QueryContext(ctx, `SELECT p.id, p.title, p.source_url FROM problems p WHERE p.source_url != ''
			UNION SELECT p.id, p.title, r.url FROM problem_records r JOIN problems p ON p.id = r.problem_id WHERE r.url != ''`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, t, u string
			if err := rows.Scan(&id, &t, &u); err != nil {
				return nil, err
			}
			if !seen[id] && (u == sourceURL || (canon != "" && feed.CanonicalURL(u) == canon)) {
				seen[id] = true
				out = append(out, Match{ID: id, Title: t, Reason: "same source URL"})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ItemExists reports whether a feed item (or alias) exists.
func (c StoreCatalog) ItemExists(ctx context.Context, id string) (bool, error) {
	_, ok, err := store.ResolveKey(ctx, c.St.DB, id)
	return ok, err
}

var correctionColumn = map[string]string{"title": "title", "statement": "statement", "status": "status", "prize": "prize",
	"source_url": "source_url", "fields": "fields", "tags": "tags"}

// Validate checks c against the catalog and the accepted contributions (others, which may
// include an older version of c itself). It returns user-facing problems (empty = valid)
// and, for duplicates, a reference to what it duplicates.
func Validate(ctx context.Context, cat Catalog, c Contribution, others []Contribution) (errs []string, dup string, err error) {
	switch c.Kind {
	case KindProblem:
		p := c.Problem
		ms, err := cat.SimilarProblems(ctx, p.Title, p.Source)
		if err != nil {
			return nil, "", err
		}
		for _, m := range ms {
			if m.ID == communityID(c.Issue) {
				continue // its own earlier import
			}
			return []string{fmt.Sprintf("This problem is already in the catalog: `%s` – %s (%s). If something about it is wrong, please open a correction instead.", m.ID, m.Title, m.Reason)}, m.ID, nil
		}
		for _, o := range others {
			if o.Kind == KindProblem && o.Issue != c.Issue && !o.Test && catalog.SameTitle(o.Problem.Title, p.Title) {
				return []string{fmt.Sprintf("Issue #%d already proposes this problem.", o.Issue)}, fmt.Sprintf("#%d", o.Issue), nil
			}
		}
	case KindLink:
		l := c.Link
		id, ok, err := cat.ResolveProblem(ctx, l.Problem)
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return []string{fmt.Sprintf("Unknown problem `%s`: use the id shown on the problem page (e.g. `erdos:20`, `lts:…`, `wiki:…`).", l.Problem)}, "", nil
		}
		for _, o := range others {
			if o.Kind != KindLink || o.Issue == c.Issue || o.Test {
				continue
			}
			oid, _, err := cat.ResolveProblem(ctx, o.Link.Problem)
			if err != nil {
				return nil, "", err
			}
			if o.Link.Paper == l.Paper && oid == id {
				return []string{fmt.Sprintf("Issue #%d already links this paper to this problem.", o.Issue)}, fmt.Sprintf("#%d", o.Issue), nil
			}
		}
	case KindCorrection:
		co := c.Correction
		id, ok, err := cat.ResolveProblem(ctx, co.Problem)
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return []string{fmt.Sprintf("Unknown problem `%s`.", co.Problem)}, "", nil
		}
		cur, err := cat.ProblemField(ctx, id, co.Field)
		if err != nil {
			return nil, "", err
		}
		if strings.TrimSpace(cur) == co.Value && !correctedBy(others, c.Issue, id, co) {
			return []string{fmt.Sprintf("`%s` of `%s` is already %q.", co.Field, id, co.Value)}, "", nil
		}
		for _, o := range others {
			if o.Kind == KindCorrection && o.Issue != c.Issue && !o.Test && o.Correction.Field == co.Field && o.Correction.Value == co.Value {
				if oid, _, _ := cat.ResolveProblem(ctx, o.Correction.Problem); oid == id {
					return []string{fmt.Sprintf("Issue #%d already makes this correction.", o.Issue)}, fmt.Sprintf("#%d", o.Issue), nil
				}
			}
		}
	case KindVote:
		t := c.Vote
		var ok bool
		var err error
		if t.Kind == model.OwnerProblem {
			var id string
			id, ok, err = cat.ResolveProblem(ctx, t.ID)
			if ok {
				t.ID = id
			}
		} else {
			ok, err = cat.ItemExists(ctx, t.ID)
		}
		if err != nil {
			return nil, "", err
		}
		if !ok {
			return []string{fmt.Sprintf("Unknown vote target `%s`.", t)}, "", nil
		}
		for _, o := range others {
			if o.Kind == KindVote && o.Issue != c.Issue && !o.Test && *o.Vote == *t {
				return []string{fmt.Sprintf("Votes for `%s` are collected in #%d – please react there.", t, o.Issue)}, fmt.Sprintf("#%d", o.Issue), nil
			}
		}
	}
	return nil, "", nil
}

// correctedBy reports whether the catalog value equals the correction because this very
// correction was already imported (re-validation after an edit must not reject it).
func correctedBy(others []Contribution, issue int, id string, co *Correction) bool {
	for _, o := range others {
		if o.Issue == issue && o.Kind == KindCorrection && o.Correction.Field == co.Field && o.Correction.Value == co.Value {
			return true
		}
	}
	return false
}

func communityID(issue int) string { return "community:" + strconv.Itoa(issue) }

var stopWords = map[string]bool{"a": true, "an": true, "the": true, "of": true, "for": true, "and": true, "in": true, "on": true,
	"to": true, "with": true, "is": true, "are": true, "by": true, "conjecture": true, "problem": true, "question": true,
	"hypothesis": true, "open": true, "s": true}

// significantWords returns the normalized title words without stop words, sorted and unique.
func significantWords(title string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.Fields(feed.NormalizeTitle(title)) {
		if !stopWords[w] && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	sort.Strings(out)
	return out
}

// sameWords: equal significant word sets of at least two words ("The twin prime
// conjecture" = "Twin prime conjecture").
func sameWords(a, b []string) bool {
	return len(a) >= 2 && strings.Join(a, " ") == strings.Join(b, " ")
}
