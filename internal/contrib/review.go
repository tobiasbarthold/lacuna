package contrib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// Review gate (docs/snapshot.md#contributions): a well-formed contribution stays pending until a
// maintainer approves it with the label "approved". GitHub lets only users with triage or write
// access set labels on someone else's issue, and the bot verifies on top that the user who
// applied the label has write access and that neither title nor body changed after the label
// was set (an edit drops the approval until the label is applied again). Only approved
// contributions are written to contrib/ and imported. Vote issues carry no text that reaches
// the catalog (their reactions are the content) and need no approval.
const (
	LabelApproved    = "approved"     // set by a maintainer
	LabelPending     = "pending"      // set by the bot: valid, waiting for review
	LabelRateLimited = "rate-limited" // set by the bot: too many issues by the author in 24 h
)

// MaxIssuesPerDay is the per-author rate limit: contribution issues beyond this many in the 24 h
// before an issue are not processed (collaborators are exempt).
const MaxIssuesPerDay = 10

// Approval records who approved a contribution and when (stored in the contribution file).
type Approval struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// Review is the review state of an issue as read from the GitHub API at check time.
type Review struct {
	Approved bool      // the approved label is valid for the current text
	By       string    // who applied the approved label last
	At       time.Time // when
	// EditedAfterApproval: the label is present but the issue changed after it was applied.
	EditedAfterApproval bool
	// Reason explains a present but invalid label ("@x has no write access", "edited after …").
	Reason string
	// AuthorTrusted: the issue author is the owner, an org member or a collaborator.
	AuthorTrusted bool
	// RecentIssues counts the author's issues created in the 24 h up to this one (itself
	// included); 0 = unknown.
	RecentIssues int
}

// RateLimited reports whether the issue exceeds the per-author limit.
func (r Review) RateLimited() bool {
	return !r.AuthorTrusted && !r.Approved && r.RecentIssues > MaxIssuesPerDay
}

// writePermission reports whether a repository permission allows approving (REST "permission"
// is admin, write, read or none; maintain maps to write).
func writePermission(p string) bool { return p == "admin" || p == "write" || p == "maintain" }

// trustedAssociation reports whether an author_association belongs to the repository's people.
func trustedAssociation(a string) bool {
	switch strings.ToUpper(a) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// ReviewClient reads issues and their review state from the GitHub API (the bot's token).
type ReviewClient struct {
	HTTP    *httpx.Client
	API     string // default https://api.github.com
	GraphQL string // default <API>/graphql
	Repo    string // owner/name
	Token   string
}

const issueQuery = `query($owner: String!, $name: String!, $n: Int!) {
  repository(owner: $owner, name: $name) {
    issue(number: $n) {
      number title body url state stateReason createdAt lastEditedAt authorAssociation
      author { login }
      labels(first: 50) { nodes { name } }
      timelineItems(last: 100, itemTypes: [LABELED_EVENT, RENAMED_TITLE_EVENT]) {
        nodes {
          __typename
          ... on LabeledEvent { createdAt actor { login } label { name } }
          ... on RenamedTitleEvent { createdAt }
        }
      }
    }
  }
}`

type gqlIssue struct {
	Number            int        `json:"number"`
	Title             string     `json:"title"`
	Body              string     `json:"body"`
	URL               string     `json:"url"`
	State             string     `json:"state"`
	StateReason       string     `json:"stateReason"`
	CreatedAt         time.Time  `json:"createdAt"`
	LastEditedAt      *time.Time `json:"lastEditedAt"`
	AuthorAssociation string     `json:"authorAssociation"`
	Author            *struct {
		Login string `json:"login"`
	} `json:"author"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Timeline struct {
		Nodes []struct {
			Type      string    `json:"__typename"`
			CreatedAt time.Time `json:"createdAt"`
			Actor     *struct {
				Login string `json:"login"`
			} `json:"actor"`
			Label *struct {
				Name string `json:"name"`
			} `json:"label"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

func (c *ReviewClient) defaults() {
	if c.API == "" {
		c.API = "https://api.github.com"
	}
	if c.GraphQL == "" {
		c.GraphQL = strings.TrimSuffix(c.API, "/") + "/graphql"
	}
	if c.Repo == "" {
		c.Repo = DefaultRepo
	}
	if c.HTTP == nil {
		c.HTTP = httpx.New(httpx.Options{})
	}
}

func (c *ReviewClient) headers() []httpx.Option {
	return []httpx.Option{httpx.NoCache(), httpx.WithHeader("Accept", "application/vnd.github+json"),
		httpx.WithHeader("Authorization", "Bearer "+c.Token), httpx.WithHeader("X-GitHub-Api-Version", "2022-11-28")}
}

// Fetch reads issue n (title, body, labels, state) and its review state in one consistent
// GraphQL query, then the approver's permission and the author's recent issue count (REST).
func (c *ReviewClient) Fetch(ctx context.Context, n int) (Issue, Review, error) {
	c.defaults()
	var is Issue
	var rv Review
	if c.Token == "" {
		return is, rv, errors.New("review: no GitHub token")
	}
	owner, name, ok := strings.Cut(c.Repo, "/")
	if !ok {
		return is, rv, fmt.Errorf("review: bad repo %q", c.Repo)
	}
	body, _ := json.Marshal(map[string]any{"query": issueQuery, "variables": map[string]any{"owner": owner, "name": name, "n": n}})
	resp, err := c.HTTP.Do(ctx, "POST", c.GraphQL, body, append(c.headers(), httpx.WithHeader("Content-Type", "application/json"), httpx.Idempotent())...)
	if err != nil {
		return is, rv, fmt.Errorf("review: graphql: %w", err)
	}
	var out struct {
		Data struct {
			Repository struct {
				Issue *gqlIssue `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return is, rv, fmt.Errorf("review: graphql: %w", err)
	}
	if len(out.Errors) > 0 {
		return is, rv, fmt.Errorf("review: graphql: %s", out.Errors[0].Message)
	}
	g := out.Data.Repository.Issue
	if g == nil {
		return is, rv, fmt.Errorf("review: issue #%d not found", n)
	}
	is = Issue{Number: g.Number, Title: g.Title, Body: g.Body, HTMLURL: g.URL, State: strings.ToLower(g.State),
		StateReason: strings.ToLower(g.StateReason), CreatedAt: g.CreatedAt}
	if g.Author != nil {
		is.User.Login = g.Author.Login
	}
	for _, l := range g.Labels.Nodes {
		is.Labels = append(is.Labels, struct {
			Name string `json:"name"`
		}{l.Name})
	}
	rv.AuthorTrusted = trustedAssociation(g.AuthorAssociation)

	// last edit of title or body, and the last time the approved label was applied
	var lastEdit time.Time
	if g.LastEditedAt != nil {
		lastEdit = *g.LastEditedAt
	}
	for _, ev := range g.Timeline.Nodes {
		switch ev.Type {
		case "RenamedTitleEvent":
			if ev.CreatedAt.After(lastEdit) {
				lastEdit = ev.CreatedAt
			}
		case "LabeledEvent":
			if ev.Label != nil && ev.Label.Name == LabelApproved && !ev.CreatedAt.Before(rv.At) {
				rv.At = ev.CreatedAt
				rv.By = ""
				if ev.Actor != nil {
					rv.By = ev.Actor.Login
				}
			}
		}
	}
	if is.hasLabel(LabelApproved) {
		switch {
		case rv.By == "":
			rv.Reason = "the approved label's author is unknown"
		case !lastEdit.IsZero() && !lastEdit.Before(rv.At):
			rv.EditedAfterApproval = true
			rv.Reason = "the issue was edited after it was approved"
		default:
			perm, err := c.permission(ctx, rv.By)
			if err != nil {
				return is, rv, err
			}
			if writePermission(perm) {
				rv.Approved = true
			} else {
				rv.Reason = fmt.Sprintf("@%s, who applied the approved label, has no write access", rv.By)
			}
		}
	}
	if !rv.AuthorTrusted && !rv.Approved && is.User.Login != "" {
		if rv.RecentIssues, err = c.recentIssues(ctx, is.User.Login, is.CreatedAt); err != nil {
			return is, rv, err
		}
	}
	return is, rv, nil
}

// permission returns login's permission on the repo (admin, write, read, none).
func (c *ReviewClient) permission(ctx context.Context, login string) (string, error) {
	resp, err := c.HTTP.Get(ctx, c.API+"/repos/"+c.Repo+"/collaborators/"+url.PathEscape(login)+"/permission", c.headers()...)
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) && se.Code == 404 {
			return "none", nil
		}
		return "", fmt.Errorf("review: permission of %s: %w", login, err)
	}
	var p struct {
		Permission string `json:"permission"`
	}
	if err := json.Unmarshal(resp.Body, &p); err != nil {
		return "", err
	}
	return p.Permission, nil
}

// recentIssues counts login's issues in the repo created in the 24 h up to created.
func (c *ReviewClient) recentIssues(ctx context.Context, login string, created time.Time) (int, error) {
	from := created.Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	to := created.UTC().Format(time.RFC3339)
	q := fmt.Sprintf("repo:%s is:issue author:%s created:%s..%s", c.Repo, login, from, to)
	resp, err := c.HTTP.Get(ctx, c.API+"/search/issues?per_page=1&q="+url.QueryEscape(q), c.headers()...)
	if err != nil {
		return 0, fmt.Errorf("review: recent issues of %s: %w", login, err)
	}
	var r struct {
		Total int `json:"total_count"`
	}
	if err := json.Unmarshal(resp.Body, &r); err != nil {
		return 0, err
	}
	return r.Total, nil
}
