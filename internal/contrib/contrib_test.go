package contrib

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

var ctx = context.Background()

func loadEvent(t *testing.T, name string) Event {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var ev Event
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// catalogDB is a small snapshot database.
func catalogDB(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, s := range []string{
		`INSERT INTO problem_records(record_id, source, problem_id, url, data) VALUES
			('erdos:1', 'erdosproblems', 'erdos:1', 'https://www.erdosproblems.com/1', '{"id":"erdos:1","title":"Erdős problem 1: sum-free sets of integers","statement":"If A is a set of n integers…","fields":["math"],"status":"open","source":"erdosproblems","source_url":"https://www.erdosproblems.com/1","license":"","attribution":"","updated_at":"2026-11-01T00:00:00Z"}'),
			('lts:2', 'lefttosolve', 'lts:2', 'https://lefttosolve.org/problems/2', '{"id":"lts:2","title":"Twin prime conjecture","statement":"There are infinitely many primes p such that p + 2 is prime.","fields":["math"],"status":"open","source":"lefttosolve","source_url":"https://lefttosolve.org/problems/2","license":"","attribution":"","updated_at":"2026-11-01T00:00:00Z"}')`,
	} {
		if _, err := st.DB.ExecContext(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := store.LoadProblemRecords(ctx, st.DB)
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := st.DB.BeginTx(ctx, nil)
	if _, err := store.SaveProblems(ctx, tx, recs, time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	if _, err := st.DB.ExecContext(ctx, `INSERT INTO items(id, kind, title) VALUES ('arxiv:2612.00009', 'paper', 'Known paper')`); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTemplatesMatchForms(t *testing.T) {
	reID := regexp.MustCompile(`(?m)^\s+id:\s*(\S+)\s*$`)
	reLabel := regexp.MustCompile(`(?m)^\s+label:\s*(.+?)\s*$`)
	for _, k := range Kinds {
		b, err := os.ReadFile(filepath.Join("..", "..", ".github", "ISSUE_TEMPLATE", k.Template()))
		if err != nil {
			t.Fatal(err)
		}
		s := strings.ReplaceAll(string(b), "\r\n", "\n") // Windows checkouts may convert line endings
		if !strings.Contains(s, `title: "`+k.TitlePrefix()+`"`) || !strings.Contains(s, `"`+string(k)+`"`) {
			t.Errorf("%s: title prefix or kind label missing", k)
		}
		ids := reID.FindAllStringSubmatch(s, -1)
		var got []string
		for _, m := range ids {
			got = append(got, m[1])
		}
		var want []string
		for _, f := range FieldsOf(k) {
			want = append(want, f.ID)
			// The field's label must follow its id in the template.
			i := strings.Index(s, "id: "+f.ID+"\n")
			if i < 0 {
				t.Errorf("%s: no id %s", k, f.ID)
				continue
			}
			if m := reLabel.FindStringSubmatch(s[i:]); m == nil || m[1] != f.Label {
				t.Errorf("%s/%s: template label %v, want %q", k, f.ID, m, f.Label)
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: template ids %v, form fields %v", k, got, want)
		}
	}
}

func TestParseForms(t *testing.T) {
	c, ok, errs := Parse(loadEvent(t, "event_problem.json").Issue)
	if !ok || len(errs) > 0 || c.Kind != KindProblem {
		t.Fatalf("problem: ok=%v errs=%v", ok, errs)
	}
	p := c.Problem
	if p.Title != "Unit distance graphs of the plane with chromatic number seven" || p.Status != "open" ||
		strings.Join(p.Fields, ",") != "math" || strings.Join(p.Tags, ",") != "combinatorics,graph coloring" || p.Prize != "" || c.Author != "alice" {
		t.Fatalf("problem: %+v", p)
	}
	c, _, errs = Parse(loadEvent(t, "event_link.json").Issue)
	if len(errs) > 0 || c.Link.Paper != "arxiv:2612.00001" || c.Link.PaperURL != "https://arxiv.org/abs/2612.00001" || c.Link.Problem != "erdos:1" {
		t.Fatalf("link: %+v %v", c.Link, errs)
	}
	c, _, errs = Parse(loadEvent(t, "event_correction.json").Issue)
	if len(errs) > 0 || c.Correction.Field != "status" || c.Correction.Value != "partial" {
		t.Fatalf("correction: %+v %v", c.Correction, errs)
	}
	if _, ok, _ := Parse(loadEvent(t, "event_bug.json").Issue); ok {
		t.Fatal("bug report must not be a contribution")
	}
	// Broken forms.
	bad := loadEvent(t, "event_problem.json").Issue
	bad.Body = strings.Replace(bad.Body, "- [X]", "- [ ]", 1)
	bad.Body = strings.Replace(bad.Body, "\nmath\n", "\nbiology\n", 1)
	bad.Body = strings.Replace(bad.Body, "https://en.wikipedia.org/wiki/Hadwiger%E2%80%93Nelson_problem", "see wikipedia", 1)
	_, _, errs = Parse(bad)
	if len(errs) != 3 {
		t.Fatalf("want 3 errors (license, field, source), got %v", errs)
	}
	corr := loadEvent(t, "event_correction.json").Issue
	corr.Body = strings.Replace(corr.Body, "partial", "proved", 1)
	corr.Body = strings.Replace(corr.Body, "https://arxiv.org/abs/1311.4600 (bounded gaps)", "_No response_", 1)
	if _, _, errs := Parse(corr); len(errs) != 2 {
		t.Fatalf("correction errors: %v", errs)
	}
	// Kind detection without labels: marker, then title prefix.
	if k, ok := DetectKind("x", RenderBody(KindLink, nil), nil); !ok || k != KindLink {
		t.Fatal("marker")
	}
	if k, ok := DetectKind("[correction] foo", "", nil); !ok || k != KindCorrection {
		t.Fatal("title prefix")
	}
}

func TestRenderBodyRoundTripAndURL(t *testing.T) {
	vals := map[string]string{"paper": "2612.00001", "problem": "erdos:1", "relation": "mentions", "license": "- [X] I license this contribution under CC BY 4.0."}
	is := Issue{Number: 7, Title: "API created", Body: RenderBody(KindLink, vals)}
	c, ok, errs := Parse(is)
	if !ok || len(errs) > 0 || c.Link.Relation != "mentions" || c.Link.Paper != "arxiv:2612.00001" || c.Link.Evidence != "" {
		t.Fatalf("round trip: %+v %v", c.Link, errs)
	}
	u := NewIssueURL(DefaultRepo, KindProblem, "Erdős–Szekeres", map[string]string{"field": "math"})
	pu, _ := url.Parse(u)
	if pu.Host != "github.com" || pu.Query().Get("template") != "new-problem.yml" || pu.Query().Get("title") != "[Problem] Erdős–Szekeres" || pu.Query().Get("field") != "math" {
		t.Fatalf("issue url %s", u)
	}
	if tg, ok := ParseTarget("`problem:erdos:20`"); !ok || tg.Kind != "problem" || tg.ID != "erdos:20" {
		t.Fatalf("target %+v", tg)
	}
}

// ok is a valid maintainer approval.
var ok = Review{Approved: true, By: "maintainer", At: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}

func TestBotCheckFlow(t *testing.T) {
	st := catalogDB(t)
	cat := StoreCatalog{st}
	dir := filepath.Join(t.TempDir(), "contrib")

	res, err := Check(ctx, cat, loadEvent(t, "event_problem.json"), dir, ok)
	if err != nil || res.Action != "accepted" || !res.Changed || res.File != "contrib/problems/101.json" || !strings.Contains(res.Comment, "community:101") {
		t.Fatalf("problem: %+v %v", res, err)
	}
	// Editing without changes: no new comment.
	ev := loadEvent(t, "event_problem.json")
	ev.Action = "edited"
	if res, _ := Check(ctx, cat, ev, dir, ok); res.Action != "unchanged" || res.Comment != "" {
		t.Fatalf("unchanged edit: %+v", res)
	}
	// A second issue with the same problem is a duplicate of #101.
	dup := loadEvent(t, "event_problem.json")
	dup.Issue.Number = 110
	if res, _ := Check(ctx, cat, dup, dir, ok); res.Action != "rejected" || !contains(res.AddLabels, LabelDuplicate) || !strings.Contains(res.Comment, "#101") {
		t.Fatalf("duplicate contribution: %+v", res)
	}
	// A problem already in the catalog (same title as lts:2) is a duplicate.
	tp := loadEvent(t, "event_problem.json")
	tp.Issue.Number = 111
	tp.Issue.Body = strings.Replace(tp.Issue.Body, "Unit distance graphs of the plane with chromatic number seven", "The twin prime conjecture", 1)
	if res, _ := Check(ctx, cat, tp, dir, ok); res.Action != "rejected" || !strings.Contains(res.Comment, "lts:2") {
		t.Fatalf("catalog duplicate: %+v", res)
	}
	// Same source URL as a catalog record.
	su := loadEvent(t, "event_problem.json")
	su.Issue.Number = 112
	su.Issue.Body = strings.Replace(su.Issue.Body, "Unit distance graphs of the plane with chromatic number seven", "A completely different long problem title", 1)
	su.Issue.Body = strings.Replace(su.Issue.Body, "https://en.wikipedia.org/wiki/Hadwiger%E2%80%93Nelson_problem", "https://www.erdosproblems.com/1", 1)
	if res, _ := Check(ctx, cat, su, dir, ok); res.Action != "rejected" || !strings.Contains(res.Comment, "same source URL") {
		t.Fatalf("source URL duplicate: %+v", res)
	}

	if res, _ := Check(ctx, cat, loadEvent(t, "event_link.json"), dir, ok); res.Action != "accepted" {
		t.Fatalf("link: %+v", res)
	}
	link2 := loadEvent(t, "event_link.json")
	link2.Issue.Number = 120
	link2.Issue.Body = strings.Replace(link2.Issue.Body, "https://arxiv.org/abs/2612.00001v2", "2612.00001", 1)
	if res, _ := Check(ctx, cat, link2, dir, ok); res.Action != "rejected" || !strings.Contains(res.Comment, "#102") {
		t.Fatalf("duplicate link: %+v", res)
	}
	unknown := loadEvent(t, "event_link.json")
	unknown.Issue.Number = 121
	unknown.Issue.Body = strings.Replace(unknown.Issue.Body, "erdos:1", "erdos:99999", 1)
	if res, _ := Check(ctx, cat, unknown, dir, ok); res.Action != "rejected" || !strings.Contains(res.Comment, "Unknown problem") {
		t.Fatalf("unknown problem: %+v", res)
	}
	if res, _ := Check(ctx, cat, loadEvent(t, "event_correction.json"), dir, ok); res.Action != "accepted" {
		t.Fatalf("correction: %+v", res)
	}
	noop := loadEvent(t, "event_correction.json")
	noop.Issue.Number = 130
	noop.Issue.Body = strings.Replace(noop.Issue.Body, "partial", "open", 1)
	if res, _ := Check(ctx, cat, noop, dir, ok); res.Action != "rejected" || !strings.Contains(res.Comment, "already") {
		t.Fatalf("no-op correction: %+v", res)
	}
	// Vote issues: valid target, then a second one for the same target is a duplicate.
	vote := Event{Action: "opened", Issue: Issue{Number: 140, Title: VoteTitle(VoteTarget{"problem", "erdos:1"}, "Erdős problem 1"),
		Body: RenderBody(KindVote, map[string]string{"target": "`problem:erdos:1`"})}}
	if res, _ := Check(ctx, cat, vote, dir, ok); res.Action != "accepted" {
		t.Fatalf("vote: %+v", res)
	}
	vote.Issue.Number = 141
	if res, _ := Check(ctx, cat, vote, dir, ok); res.Action != "rejected" || !strings.Contains(res.Comment, "#140") {
		t.Fatalf("duplicate vote issue: %+v", res)
	}
	// An edit that breaks an accepted contribution withdraws it.
	br := loadEvent(t, "event_link.json")
	br.Action = "edited"
	br.Issue.Body = strings.Replace(br.Issue.Body, "erdos:1", "_No response_", 1)
	if res, _ := Check(ctx, cat, br, dir, ok); res.Action != "rejected" || !res.Changed {
		t.Fatalf("broken edit: %+v", res)
	}
	// Closing as not planned withdraws; closing as completed keeps.
	cl := loadEvent(t, "event_correction.json")
	cl.Action, cl.Issue.State, cl.Issue.StateReason = "closed", "closed", "completed"
	if res, _ := Check(ctx, cat, cl, dir, ok); res.Action != "unchanged" {
		t.Fatalf("closed completed: %+v", res)
	}
	cl.Issue.StateReason = "not_planned"
	if res, _ := Check(ctx, cat, cl, dir, ok); res.Action != "removed" || !res.Changed {
		t.Fatalf("closed not planned: %+v", res)
	}
	if res, _ := Check(ctx, cat, loadEvent(t, "event_bug.json"), dir, ok); res.Action != "ignored" || res.Comment != "" {
		t.Fatalf("bug: %+v", res)
	}
	cs, err := Load(dir)
	if err != nil || len(cs) != 2 { // problem 101, vote 140
		t.Fatalf("stored: %d %v", len(cs), err)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestImportAndVotes(t *testing.T) {
	st := catalogDB(t)
	cat := StoreCatalog{st}
	dir := filepath.Join(t.TempDir(), "contrib")
	for _, f := range []string{"event_problem.json", "event_link.json", "event_correction.json"} {
		if res, err := Check(ctx, cat, loadEvent(t, f), dir, ok); err != nil || res.Action != "accepted" {
			t.Fatalf("%s: %+v %v", f, res, err)
		}
	}
	// A link to a paper the feed has not seen, and a test contribution.
	l2 := loadEvent(t, "event_link.json")
	l2.Issue.Number = 150
	l2.Issue.Body = strings.Replace(l2.Issue.Body, "erdos:1", "lts:2", 1)
	l2.Issue.Body = strings.Replace(l2.Issue.Body, "https://arxiv.org/abs/2612.00001v2", "https://doi.org/10.4007/annals.2014.179.3.7", 1)
	l2.Issue.Body = strings.Replace(l2.Issue.Body, "Spectral gaps of random graphs", "Bounded gaps between primes", 1)
	if res, _ := Check(ctx, cat, l2, dir, ok); res.Action != "accepted" {
		t.Fatalf("doi link: %+v", res)
	}
	tst := loadEvent(t, "event_problem.json")
	tst.Issue.Number = 160
	tst.Issue.Labels = append(tst.Issue.Labels, struct {
		Name string `json:"name"`
	}{LabelTest})
	tst.Issue.Body = strings.Replace(tst.Issue.Body, "Unit distance graphs of the plane with chromatic number seven", "TEST: a clearly marked test problem title", 1)
	if res, _ := Check(ctx, cat, tst, dir, ok); res.Action != "accepted" || !strings.Contains(res.Comment, "test issue") {
		t.Fatalf("test issue: %+v", res)
	}
	cs, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	stats, err := Import(ctx, st, cs, now)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Problems != 1 || !stats.Rebuilt || stats.Links != 2 || stats.StubItems != 2 || stats.Corrections != 1 || stats.Test != 1 {
		t.Fatalf("import: %+v", stats)
	}
	p, ok, err := st.GetProblem(ctx, "community:101")
	if err != nil || !ok || p.Source != "community" || p.License != "CC-BY-4.0" || !strings.Contains(p.Attribution, "@alice") {
		t.Fatalf("community problem: %+v %v %v", p, ok, err)
	}
	if p, _, _ := st.GetProblem(ctx, "lts:2"); p.Status != "partial" {
		t.Fatalf("correction not applied: %s", p.Status)
	}
	if _, ok, _ := st.GetProblem(ctx, "community:160"); ok {
		t.Fatal("test contribution imported")
	}
	var n int
	st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM edges WHERE origin = 'community'`).Scan(&n)
	if n != 2 {
		t.Fatalf("community edges %d", n)
	}
	it, ok, _ := st.GetItem(ctx, "arxiv:2612.00001")
	if !ok || it.Title != "Spectral gaps of random graphs" {
		t.Fatalf("stub item %+v", it)
	}
	// Second import: nothing changes.
	stats, err = Import(ctx, st, cs, now.Add(24*time.Hour))
	if err != nil || stats.Rebuilt || stats.Corrections != 0 || stats.StubItems != 0 {
		t.Fatalf("idempotent import: %+v %v", stats, err)
	}
	// Votes: reactions on the problem issue, a link issue and a vote issue.
	vote := Contribution{Kind: KindVote, Issue: 170, Vote: &VoteTarget{"problem", "lts:2"}}
	issues := []Issue{
		{Number: 101, Reactions: Reactions{PlusOne: 3, Heart: 1, MinusOne: 1}},
		{Number: 102, Reactions: Reactions{PlusOne: 2}},
		{Number: 170, Reactions: Reactions{PlusOne: 1, Rocket: 1}},
		{Number: 160, Reactions: Reactions{PlusOne: 9}}, // test issue: ignored
	}
	vs, err := ApplyVotes(ctx, st, append(cs, vote), issues, now)
	if err != nil || vs.Issues != 3 || vs.Targets["problem"] != 2 || vs.Targets[OwnerContribution] != 1 {
		t.Fatalf("votes: %+v %v", vs, err)
	}
	for _, c := range []struct {
		kind, id, scorer string
		want             float64
	}{{"problem", "community:101", "votes", 3}, {"problem", "community:101", "votes_up", 4}, {"problem", "lts:2", "votes", 2},
		{OwnerContribution, "issue:102", "votes", 2}} {
		got, ok, err := st.Score(ctx, c.kind, c.id, c.scorer)
		if err != nil || !ok || got != c.want {
			t.Errorf("%s %s %s = %v (%v %v), want %v", c.kind, c.id, c.scorer, got, ok, err, c.want)
		}
	}
	// Withdrawing contributions removes them on the next import.
	Remove(dir, 101)
	Remove(dir, 102)
	cs, _ = Load(dir)
	stats, err = Import(ctx, st, cs, now.Add(48*time.Hour))
	if err != nil || !stats.Rebuilt || stats.Links != 1 {
		t.Fatalf("withdraw: %+v %v", stats, err)
	}
	if _, ok, _ := st.GetProblem(ctx, "community:101"); ok {
		t.Fatal("withdrawn problem still there")
	}
}

func TestFetchIssues(t *testing.T) {
	var pages atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("labels") != "contribution" || r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("bad request %s", r.URL)
		}
		pages.Add(1)
		var out []map[string]any
		start := 1
		n := 100
		if r.URL.Query().Get("page") == "2" {
			start, n = 101, 5
		}
		for i := start; i < start+n; i++ {
			out = append(out, map[string]any{"number": i, "reactions": map[string]int{"+1": i % 3, "-1": 1}})
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	c := httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond})
	is, err := FetchIssues(ctx, c, srv.URL, "o/r", LabelContribution, "t")
	if err != nil || len(is) != 105 || pages.Load() != 2 || is[4].Reactions.PlusOne != 2 || is[4].Reactions.Down() != 1 {
		t.Fatalf("fetch: %d %v pages=%d", len(is), err, pages.Load())
	}
}

func TestDeviceFlowAndToken(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Header.Get("Accept") != "application/json" || r.Form.Get("client_id") != ClientID {
			t.Errorf("bad request %s %v", r.URL.Path, r.Form)
		}
		switch r.URL.Path {
		case "/login/device/code":
			if r.Form.Get("scope") != "public_repo" {
				t.Errorf("scope %q", r.Form.Get("scope"))
			}
			w.Write([]byte(`{"device_code":"dc1","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
		case "/login/oauth/access_token":
			if r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" || r.Form.Get("device_code") != "dc1" {
				t.Errorf("poll form %v", r.Form)
			}
			switch polls.Add(1) {
			case 1:
				w.Write([]byte(`{"error":"authorization_pending"}`))
			case 2:
				w.Write([]byte(`{"error":"slow_down","interval":10}`))
			default:
				w.Write([]byte(`{"access_token":"gho_test","token_type":"bearer","scope":"public_repo"}`))
			}
		}
	}))
	defer srv.Close()
	var waits []time.Duration
	f := &DeviceFlow{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), BaseURL: srv.URL,
		Sleep: func(ctx context.Context, d time.Duration) error { waits = append(waits, d); return nil }}
	dc, err := f.Start(ctx)
	if err != nil || dc.UserCode != "ABCD-1234" {
		t.Fatalf("start: %+v %v", dc, err)
	}
	tok, err := f.Poll(ctx, dc)
	if err != nil || tok.AccessToken != "gho_test" || polls.Load() != 3 {
		t.Fatalf("poll: %+v %v", tok, err)
	}
	if len(waits) != 3 || waits[0] != 5*time.Second || waits[2] != 10*time.Second {
		t.Fatalf("waits %v", waits)
	}
	dir := filepath.Join(t.TempDir(), "data")
	if err := SaveToken(dir, tok); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(TokenPath(dir))
	if err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) { // Windows has no POSIX modes (the profile dir is private)
		t.Fatalf("token file mode %v %v", fi.Mode(), err)
	}
	got, err := LoadToken(dir)
	if err != nil || got.AccessToken != "gho_test" {
		t.Fatalf("load: %+v %v", got, err)
	}
	if err := DeleteToken(dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadToken(dir); got != nil {
		t.Fatal("token after logout")
	}
	// Denied.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"error":"access_denied"}`))
	}))
	defer srv2.Close()
	f.BaseURL = srv2.URL
	if _, err := f.Poll(ctx, &DeviceCode{DeviceCode: "x", Interval: 1, ExpiresIn: 60}); err != ErrDenied {
		t.Fatalf("denied: %v", err)
	}
}

func TestGitHubClientVote(t *testing.T) {
	var created, reacted atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_x" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.URL.Path == "/user":
			w.Write([]byte(`{"login":"dave"}`))
		case r.URL.Path == "/search/issues":
			q := r.URL.Query().Get("q")
			if !strings.Contains(q, "repo:o/r") || !strings.Contains(q, "[problem:erdos:1]") {
				t.Errorf("search q %q", q)
			}
			if created.Load() == 0 {
				w.Write([]byte(`{"items":[{"number":3,"title":"[Vote] other [problem:erdos:10]","state":"open"}]}`))
			} else {
				w.Write([]byte(`{"items":[{"number":9,"title":"[Vote] Erdős 1 [problem:erdos:1]","state":"open"}]}`))
			}
		case r.URL.Path == "/repos/o/r/issues" && r.Method == "POST":
			created.Add(1)
			var in struct {
				Title, Body string
				Labels      []string
			}
			json.NewDecoder(r.Body).Decode(&in)
			c, ok, errs := Parse(Issue{Number: 9, Title: in.Title, Body: in.Body})
			if !ok || len(errs) > 0 || c.Kind != KindVote || c.Vote.String() != "problem:erdos:1" || in.Title != "[Vote] Erdős 1 [problem:erdos:1]" {
				t.Errorf("created issue does not parse: %+v %v %q", c, errs, in.Title)
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"number":9,"html_url":"https://github.com/o/r/issues/9"}`))
		case r.URL.Path == "/repos/o/r/issues/9/reactions":
			reacted.Add(1)
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			if in["content"] != "+1" && in["content"] != "-1" {
				t.Errorf("reaction %v", in)
			}
			w.WriteHeader(201)
			w.Write([]byte(`{"id":77}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	g := &GitHub{HTTP: httpx.New(httpx.Options{IgnoreRobots: true, DefaultInterval: time.Millisecond}), API: srv.URL, Repo: "o/r", Token: "gho_x"}
	if l, err := g.User(ctx); err != nil || l != "dave" {
		t.Fatalf("user %q %v", l, err)
	}
	n, err := g.Vote(ctx, VoteTarget{"problem", "erdos:1"}, "Erdős 1", true)
	if err != nil || n != 9 || created.Load() != 1 || reacted.Load() != 1 {
		t.Fatalf("first vote: %d %v created=%d", n, err, created.Load())
	}
	n, err = g.Vote(ctx, VoteTarget{"problem", "erdos:1"}, "Erdős 1", false)
	if err != nil || n != 9 || created.Load() != 1 || reacted.Load() != 2 {
		t.Fatalf("second vote reuses the issue: %d %v created=%d", n, err, created.Load())
	}
	if _, err := (&GitHub{API: srv.URL}).React(ctx, 9, "+1"); err == nil {
		t.Fatal("react without token must fail")
	}
}
