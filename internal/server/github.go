package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/contrib"
	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/model"
)

// Contributions from the app (docs/snapshot.md#contributions): GitHub login via the OAuth device
// flow (the user enters a code on github.com; Lacuna never sees a password), then new problems,
// paper↔problem links, corrections and votes become issues / reactions in the public repo,
// created by the user's account. Without a login every action falls back to GitHub's prefilled
// issue form in the browser.

// GitHubOptions configure the GitHub endpoints (tests point them at a fake server).
type GitHubOptions struct {
	HTTP  *httpx.Client
	API   string // default https://api.github.com
	Base  string // default https://github.com (device flow)
	Repo  string // default contrib.DefaultRepo
	Sleep func(ctx context.Context, d time.Duration) error
}

func (s *Server) ghRepo() string {
	if s.opt.GitHub.Repo != "" {
		return s.opt.GitHub.Repo
	}
	return contrib.DefaultRepo
}

func (s *Server) ghHTTP() *httpx.Client {
	if s.opt.GitHub.HTTP == nil {
		s.opt.GitHub.HTTP = httpx.New(httpx.Options{Logf: s.opt.Logf})
	}
	return s.opt.GitHub.HTTP
}

// ghClient returns the API client of the logged-in user, or nil when logged out.
func (s *Server) ghClient() (*contrib.GitHub, *contrib.Token, error) {
	tok, err := contrib.LoadToken(s.opt.DataDir)
	if err != nil || tok == nil {
		return nil, nil, err
	}
	return &contrib.GitHub{HTTP: s.ghHTTP(), API: s.opt.GitHub.API, Repo: s.ghRepo(), Token: tok.AccessToken}, tok, nil
}

// loginState is a device-flow login in progress.
type loginState struct {
	code    *contrib.DeviceCode
	expires time.Time
	cancel  context.CancelFunc
	err     string
}

func (s *Server) handleGitHubGet(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"logged_in": false, "repo": s.ghRepo(), "scope": contrib.Scope}
	tok, err := contrib.LoadToken(s.opt.DataDir)
	if err != nil {
		out["error"] = err.Error()
	}
	if tok != nil {
		out["logged_in"], out["login"], out["scope"] = true, tok.Login, tok.Scope
	}
	s.ghMu.Lock()
	if l := s.login; l != nil {
		if l.err != "" {
			out["error"] = l.err
		} else if l.code != nil {
			out["pending"] = map[string]any{"user_code": l.code.UserCode, "verification_uri": l.code.VerificationURI,
				"expires_at": l.expires.UTC()}
		}
	}
	s.ghMu.Unlock()
	writeJSON(w, out)
}

// handleGitHubLogin starts the device flow and polls GitHub in the background; the UI shows the
// code, opens the verification page and polls GET /api/github until logged_in.
func (s *Server) handleGitHubLogin(w http.ResponseWriter, r *http.Request) {
	s.ghMu.Lock()
	if s.login != nil && s.login.cancel != nil {
		s.login.cancel()
	}
	s.login = nil
	s.ghMu.Unlock()
	flow := &contrib.DeviceFlow{HTTP: s.ghHTTP(), BaseURL: s.opt.GitHub.Base, Sleep: s.opt.GitHub.Sleep}
	sctx, scancel := context.WithTimeout(r.Context(), 30*time.Second)
	dc, err := flow.Start(sctx)
	scancel()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(max(dc.ExpiresIn, 60))*time.Second)
	st := &loginState{code: dc, expires: s.opt.Now().Add(time.Duration(dc.ExpiresIn) * time.Second), cancel: cancel}
	s.ghMu.Lock()
	s.login = st
	s.ghMu.Unlock()
	go func() {
		defer cancel()
		tok, err := flow.Poll(ctx, dc)
		if err == nil {
			gh := &contrib.GitHub{HTTP: s.ghHTTP(), API: s.opt.GitHub.API, Token: tok.AccessToken}
			if login, uerr := gh.User(ctx); uerr == nil {
				tok.Login = login
			}
			err = contrib.SaveToken(s.opt.DataDir, tok)
		}
		s.ghMu.Lock()
		defer s.ghMu.Unlock()
		if s.login != st {
			return // cancelled or replaced
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			st.code, st.err = nil, err.Error()
			return
		}
		s.login = nil
	}()
	writeJSON(w, map[string]any{"user_code": dc.UserCode, "verification_uri": dc.VerificationURI, "expires_at": st.expires.UTC()})
}

func (s *Server) handleGitHubLogout(w http.ResponseWriter, r *http.Request) {
	s.ghMu.Lock()
	if s.login != nil && s.login.cancel != nil {
		s.login.cancel()
	}
	s.login = nil
	s.ghMu.Unlock()
	if err := contrib.DeleteToken(s.opt.DataDir); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"ok": true, "revoke_url": "https://github.com/settings/applications"})
}

// writeGitHubErr maps GitHub API errors: a revoked or expired token asks for a new login.
func writeGitHubErr(w http.ResponseWriter, err error) {
	var se *httpx.StatusError
	if errors.As(err, &se) && (se.Code == http.StatusUnauthorized) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"error":"GitHub rejected the stored login (revoked or expired). Log in again.","code":"github_auth"}`+"\n")
		return
	}
	writeErr(w, http.StatusBadGateway, "GitHub: "+err.Error())
}

// contributeKinds are the forms the UI can submit.
var contributeKinds = map[string]contrib.Kind{
	"new-problem": contrib.KindProblem, "paper-link": contrib.KindLink, "correction": contrib.KindCorrection,
}

// handleContribute opens a contribution issue {"kind": "correction", "title": "…", "values":
// {field id: value}, "consent": true}. Logged in: the issue is created with the user's account
// ({"created": true, "number", "url"}); otherwise the prefilled web form ({"created": false,
// "url"}) for the browser.
func (s *Server) handleContribute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind    string            `json:"kind"`
		Title   string            `json:"title"`
		Values  map[string]string `json:"values"`
		Consent bool              `json:"consent"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "need {kind, title, values, consent}")
		return
	}
	k, ok := contributeKinds[req.Kind]
	if !ok {
		writeErr(w, http.StatusBadRequest, "kind must be new-problem, paper-link or correction")
		return
	}
	vals := map[string]string{}
	for _, f := range contrib.FieldsOf(k) {
		if v := strings.TrimSpace(req.Values[f.ID]); v != "" && f.ID != "license" {
			if len(v) > 20000 {
				writeErr(w, http.StatusBadRequest, f.Label+" is too long")
				return
			}
			vals[f.ID] = v
		}
	}
	if p := vals["paper"]; strings.HasPrefix(p, "arxiv:") {
		vals["paper"] = strings.TrimPrefix(p, "arxiv:") // feed item id → the arXiv id the form expects
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = contributionTitle(k, vals)
	}
	if missing := missingFields(k, vals); len(missing) > 0 {
		writeErr(w, http.StatusBadRequest, "required: "+strings.Join(missing, ", "))
		return
	}
	formURL := contrib.NewIssueURL(s.ghRepo(), k, title, vals)
	gh, _, err := s.ghClient()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if gh == nil {
		writeJSON(w, map[string]any{"created": false, "url": formURL})
		return
	}
	if !req.Consent {
		writeErr(w, http.StatusBadRequest, "please agree to the CC BY 4.0 license of the contribution")
		return
	}
	vals["license"] = contrib.LicenseConsent(k)
	is, err := gh.CreateIssue(r.Context(), contrib.Draft{Kind: k, Title: title, Values: vals})
	if err != nil {
		writeGitHubErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"created": true, "number": is.Number, "url": issueURL(s.ghRepo(), is.Number), "form_url": formURL})
}

func issueURL(repo string, n int) string {
	return "https://github.com/" + repo + "/issues/" + strconv.Itoa(n)
}

// missingFields lists the required form fields that are empty (the bot checks the rest).
func missingFields(k contrib.Kind, v map[string]string) []string {
	var req []string
	switch k {
	case contrib.KindProblem:
		req = []string{"title", "statement", "field", "status"}
	case contrib.KindLink:
		req = []string{"paper", "problem", "relation"}
	case contrib.KindCorrection:
		req = []string{"problem", "field", "value"}
	}
	var out []string
	for _, id := range req {
		if v[id] == "" {
			out = append(out, id)
		}
	}
	return out
}

// contributionTitle derives an issue title from the form values.
func contributionTitle(k contrib.Kind, v map[string]string) string {
	switch k {
	case contrib.KindProblem:
		return v["title"]
	case contrib.KindLink:
		return v["paper"] + " ↔ " + v["problem"]
	case contrib.KindCorrection:
		return v["field"] + " of " + v["problem"]
	}
	return ""
}

// votePrefKey stores the user's own vote locally: "up|down:<issue>:<reaction id>".
func votePrefKey(kind, id string) string { return "vote:" + kind + ":" + id }

func (s *Server) myVote(ctx context.Context, kind, id string) (dir string, issue int, reaction int64) {
	var v string
	if err := s.user.DB.QueryRowContext(ctx, `SELECT value FROM prefs WHERE key = ?`, votePrefKey(kind, id)).Scan(&v); err != nil {
		return "", 0, 0
	}
	parts := strings.Split(v, ":")
	if len(parts) != 3 {
		return "", 0, 0
	}
	issue, _ = strconv.Atoi(parts[1])
	reaction, _ = strconv.ParseInt(parts[2], 10, 64)
	return parts[0], issue, reaction
}

// handleVote casts, changes or takes back the user's vote {"kind": "problem", "id": "…",
// "vote": "up" | "down" | ""} as a 👍/👎 reaction on the target's vote issue (opened on the
// first vote). Logged out: {"voted": false, "url": prefilled vote-issue form}.
func (s *Server) handleVote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Vote string `json:"vote"`
	}
	if err := readJSON(r, &req); err != nil || req.ID == "" {
		writeErr(w, http.StatusBadRequest, "need {kind, id, vote}")
		return
	}
	if req.Kind != model.OwnerProblem && req.Kind != model.OwnerItem {
		writeErr(w, http.StatusBadRequest, "kind must be problem or item")
		return
	}
	if req.Vote != "up" && req.Vote != "down" && req.Vote != "" {
		writeErr(w, http.StatusBadRequest, "vote must be up, down or empty")
		return
	}
	ctx := r.Context()
	sn, err := s.snapshot(ctx)
	if err != nil {
		s.writeDataErr(w, err)
		return
	}
	label := ""
	if req.Kind == model.OwnerProblem {
		p, ok, err := sn.st.GetProblem(ctx, req.ID)
		if err != nil || !ok {
			writeErr(w, http.StatusNotFound, "problem not found")
			return
		}
		req.ID, label = p.ID, p.Title
	} else {
		rows, err := sn.itemRows(ctx, []string{req.ID})
		if err != nil || len(rows) == 0 {
			writeErr(w, http.StatusNotFound, "item not found")
			return
		}
		label = rows[0].Title
	}
	t := contrib.VoteTarget{Kind: req.Kind, ID: req.ID}
	gh, _, err := s.ghClient()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if gh == nil {
		u := contrib.NewIssueURL(s.ghRepo(), contrib.KindVote, strings.TrimPrefix(contrib.VoteTitle(t, label), contrib.KindVote.TitlePrefix()),
			map[string]string{"target": "`" + t.String() + "`"})
		writeJSON(w, map[string]any{"voted": false, "url": u})
		return
	}
	prev, prevIssue, prevReaction := s.myVote(ctx, req.Kind, req.ID)
	if prev == req.Vote {
		writeJSON(w, map[string]any{"voted": prev != "", "vote": prev, "issue": prevIssue, "url": issueURL(s.ghRepo(), prevIssue)})
		return
	}
	if prev != "" && prevIssue > 0 && prevReaction > 0 {
		var se *httpx.StatusError
		if err := gh.Unreact(ctx, prevIssue, prevReaction); err != nil && !(errors.As(err, &se) && se.Code == http.StatusNotFound) {
			writeGitHubErr(w, err)
			return
		}
	}
	key := votePrefKey(req.Kind, req.ID)
	if req.Vote == "" {
		_, _ = s.user.DB.ExecContext(ctx, `DELETE FROM prefs WHERE key = ?`, key)
		writeJSON(w, map[string]any{"voted": false, "vote": "", "issue": prevIssue})
		return
	}
	n, rid, err := gh.CastVote(ctx, t, label, req.Vote == "up")
	if err != nil {
		_, _ = s.user.DB.ExecContext(ctx, `DELETE FROM prefs WHERE key = ?`, key)
		writeGitHubErr(w, err)
		return
	}
	_, _ = s.user.DB.ExecContext(ctx, `INSERT INTO prefs(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, fmt.Sprintf("%s:%d:%d", req.Vote, n, rid))
	writeJSON(w, map[string]any{"voted": true, "vote": req.Vote, "issue": n, "url": issueURL(s.ghRepo(), n)})
}

// myVoteDir is the user's own vote on a target ("up", "down" or "").
func (s *Server) myVoteDir(ctx context.Context, kind, id string) string {
	d, _, _ := s.myVote(ctx, kind, id)
	return d
}
