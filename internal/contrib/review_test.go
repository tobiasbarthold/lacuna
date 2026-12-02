package contrib

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// TestReviewGate: valid contributions wait for a maintainer approval, edits after approval
// withdraw them, authors over the rate limit are skipped, and Import ignores unapproved files.
func TestReviewGate(t *testing.T) {
	st := catalogDB(t)
	cat := StoreCatalog{st}
	dir := filepath.Join(t.TempDir(), "contrib")

	ev := loadEvent(t, "event_problem.json")
	res, err := Check(ctx, cat, ev, dir, Review{})
	if err != nil || res.Action != "pending" || res.Changed || !contains(res.AddLabels, LabelPending) || !strings.Contains(res.Comment, "maintainer") {
		t.Fatalf("unapproved: %+v %v", res, err)
	}
	if cs, _ := Load(dir); len(cs) != 0 {
		t.Fatalf("pending contributions must not be written: %d", len(cs))
	}
	// already pending: no second comment
	ev.Issue.Labels = append(ev.Issue.Labels, struct {
		Name string `json:"name"`
	}{LabelPending})
	if res, _ := Check(ctx, cat, ev, dir, Review{}); res.Action != "pending" || res.Comment != "" {
		t.Fatalf("repeat pending: %+v", res)
	}
	// approved → written with the approver
	res, _ = Check(ctx, cat, ev, dir, ok)
	if res.Action != "accepted" || !res.Changed || !contains(res.RemoveLabels, LabelPending) || !strings.Contains(res.Comment, "approved by @maintainer") {
		t.Fatalf("approved: %+v", res)
	}
	cs, _ := Load(dir)
	if len(cs) != 1 || cs[0].Approval == nil || cs[0].Approval.By != "maintainer" {
		t.Fatalf("stored approval: %+v", cs)
	}
	// edited after approval → withdrawn, approved label removed, comment
	ev.Action = "edited"
	res, _ = Check(ctx, cat, ev, dir, Review{EditedAfterApproval: true, Reason: "edited", By: "maintainer"})
	if res.Action != "pending" || !res.Changed || !contains(res.RemoveLabels, LabelApproved) || !strings.Contains(res.Comment, "edited after") {
		t.Fatalf("edit after approval: %+v", res)
	}
	if cs, _ := Load(dir); len(cs) != 0 {
		t.Fatalf("edited contribution must be withdrawn: %d", len(cs))
	}
	// a label set by someone without write access does not count
	res, _ = Check(ctx, cat, ev, dir, Review{By: "rando", Reason: "@rando has no write access"})
	if res.Action != "pending" || !contains(res.RemoveLabels, LabelApproved) || !strings.Contains(res.Comment, "does not count") {
		t.Fatalf("foreign label: %+v", res)
	}
	// rate limit: the 11th issue of an author within 24 h is skipped; collaborators are exempt
	res, _ = Check(ctx, cat, ev, dir, Review{RecentIssues: MaxIssuesPerDay + 1})
	if res.Action != "rate-limited" || !contains(res.AddLabels, LabelRateLimited) || res.Changed || res.Comment == "" {
		t.Fatalf("rate limit: %+v", res)
	}
	if res, _ := Check(ctx, cat, ev, dir, Review{RecentIssues: 50, AuthorTrusted: true}); res.Action != "pending" {
		t.Fatalf("trusted author: %+v", res)
	}
	// votes need no approval
	vote := Event{Action: "opened", Issue: Issue{Number: 140, Title: VoteTitle(VoteTarget{"problem", "erdos:1"}, "Erdős problem 1"),
		Body: RenderBody(KindVote, map[string]string{"target": "`problem:erdos:1`"})}}
	if res, _ := Check(ctx, cat, vote, dir, Review{}); res.Action != "accepted" {
		t.Fatalf("vote: %+v", res)
	}
	// Import skips files without an approval (hand-written or from the old bot)
	c, _, _ := Parse(loadEvent(t, "event_problem.json").Issue)
	if _, err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	cs, _ = Load(dir)
	stats, err := Import(ctx, st, cs, time.Now())
	if err != nil || stats.Unapproved != 1 || stats.Problems != 0 {
		t.Fatalf("import of unapproved: %+v %v", stats, err)
	}
}

// TestReviewClientFetch checks the API side of the gate against a fake GitHub.
func TestReviewClientFetch(t *testing.T) {
	labeled := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	edited := "null"
	labeler := "tobiasbarthold"
	var searches []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("missing token: %s", r.URL)
		}
		switch {
		case r.URL.Path == "/graphql":
			b, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(b), `"n":7`) || !strings.Contains(string(b), `"owner":"o"`) {
				t.Errorf("graphql vars: %s", b)
			}
			io.WriteString(w, `{"data":{"repository":{"issue":{"number":7,"title":"[Problem] X","body":"b","url":"https://github.com/o/r/issues/7",
				"state":"OPEN","stateReason":null,"createdAt":"2026-12-02T09:00:00Z","lastEditedAt":`+edited+`,"authorAssociation":"NONE",
				"author":{"login":"alice"},"labels":{"nodes":[{"name":"new-problem"},{"name":"approved"}]},
				"timelineItems":{"nodes":[
				 {"__typename":"LabeledEvent","createdAt":"2026-12-02T09:30:00Z","actor":{"login":"alice"},"label":{"name":"new-problem"}},
				 {"__typename":"LabeledEvent","createdAt":"`+labeled.Format(time.RFC3339)+`","actor":{"login":"`+labeler+`"},"label":{"name":"approved"}}]}}}}}`)
		case strings.HasSuffix(r.URL.Path, "/permission"):
			perm := "read"
			if strings.Contains(r.URL.Path, "/tobiasbarthold/") {
				perm = "admin"
			}
			json.NewEncoder(w).Encode(map[string]string{"permission": perm})
		case r.URL.Path == "/search/issues":
			searches = append(searches, r.URL.Query().Get("q"))
			io.WriteString(w, `{"total_count":3}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &ReviewClient{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), API: srv.URL, Repo: "o/r", Token: "tok"}
	is, rv, err := c.Fetch(ctx, 7)
	if err != nil || is.Number != 7 || is.User.Login != "alice" || is.State != "open" || !is.hasLabel(LabelApproved) {
		t.Fatalf("issue: %+v %v", is, err)
	}
	if !rv.Approved || rv.By != "tobiasbarthold" || !rv.At.Equal(labeled) || rv.AuthorTrusted {
		t.Fatalf("approval by the owner: %+v", rv)
	}
	if len(searches) != 0 {
		t.Fatalf("approved issues need no rate-limit search: %v", searches)
	}
	// edited after the label → not approved, and the rate-limit count is read
	edited = `"2026-12-02T11:00:00Z"`
	_, rv, err = c.Fetch(ctx, 7)
	if err != nil || rv.Approved || !rv.EditedAfterApproval || rv.RecentIssues != 3 {
		t.Fatalf("edited after approval: %+v %v", rv, err)
	}
	if len(searches) != 1 || !strings.Contains(searches[0], "author:alice created:2026-12-01T09:00:00Z..2026-12-02T09:00:00Z") {
		t.Fatalf("search query: %v", searches)
	}
	// label applied by someone without write access
	edited, labeler = "null", "mallory"
	_, rv, err = c.Fetch(ctx, 7)
	if err != nil || rv.Approved || !strings.Contains(rv.Reason, "@mallory") {
		t.Fatalf("label by a non-collaborator: %+v %v", rv, err)
	}
}
