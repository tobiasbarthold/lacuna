package contrib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// ClientID is Lacuna's public GitHub OAuth app (device flow enabled, no secret needed).
const ClientID = "Ov23liMWD6DgDZr6lV8d"

// Scope needed to open issues and add reactions on the public repo.
const Scope = "public_repo"

// DeviceCode is the first device-flow step: show UserCode and VerificationURI to the user.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// Token is a stored GitHub access token.
type Token struct {
	AccessToken string    `json:"access_token"`
	TokenType   string    `json:"token_type"`
	Scope       string    `json:"scope"`
	Login       string    `json:"login,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// Device flow errors.
var (
	ErrDenied  = errors.New("github login: access denied by the user")
	ErrExpired = errors.New("github login: the code expired, start again")
)

// DeviceFlow runs GitHub's OAuth device flow.
type DeviceFlow struct {
	HTTP     *httpx.Client
	BaseURL  string // default https://github.com
	ClientID string // default ClientID
	Scope    string // default Scope
	// Sleep waits between polls (tests replace it).
	Sleep func(ctx context.Context, d time.Duration) error
}

func (f *DeviceFlow) defaults() {
	if f.BaseURL == "" {
		f.BaseURL = "https://github.com"
	}
	if f.ClientID == "" {
		f.ClientID = ClientID
	}
	if f.Scope == "" {
		f.Scope = Scope
	}
	if f.HTTP == nil {
		f.HTTP = httpx.New(httpx.Options{})
	}
	if f.Sleep == nil {
		f.Sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		}
	}
}

func (f *DeviceFlow) post(ctx context.Context, path string, form url.Values, v any) error {
	resp, err := f.HTTP.Do(ctx, "POST", f.BaseURL+path, []byte(form.Encode()),
		httpx.WithHeader("Accept", "application/json"), httpx.WithHeader("Content-Type", "application/x-www-form-urlencoded"), httpx.Idempotent())
	if err != nil {
		return err
	}
	return json.Unmarshal(resp.Body, v)
}

// Start requests a device and user code.
func (f *DeviceFlow) Start(ctx context.Context) (*DeviceCode, error) {
	f.defaults()
	var dc DeviceCode
	var e struct {
		Error string `json:"error"`
		Desc  string `json:"error_description"`
	}
	resp, err := f.HTTP.Do(ctx, "POST", f.BaseURL+"/login/device/code", []byte(url.Values{"client_id": {f.ClientID}, "scope": {f.Scope}}.Encode()),
		httpx.WithHeader("Accept", "application/json"), httpx.WithHeader("Content-Type", "application/x-www-form-urlencoded"), httpx.Idempotent())
	if err != nil {
		return nil, fmt.Errorf("github login: %w", err)
	}
	json.Unmarshal(resp.Body, &e)
	if e.Error != "" {
		return nil, fmt.Errorf("github login: %s: %s", e.Error, e.Desc)
	}
	if err := json.Unmarshal(resp.Body, &dc); err != nil || dc.DeviceCode == "" {
		return nil, fmt.Errorf("github login: unexpected response %q", string(resp.Body))
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	return &dc, nil
}

// Poll waits until the user authorised the device (or denied / the code expired).
func (f *DeviceFlow) Poll(ctx context.Context, dc *DeviceCode) (*Token, error) {
	f.defaults()
	interval := time.Duration(dc.Interval) * time.Second
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	for {
		if dc.ExpiresIn > 0 && time.Now().After(deadline) {
			return nil, ErrExpired
		}
		if err := f.Sleep(ctx, interval); err != nil {
			return nil, err
		}
		var r struct {
			Token
			Error    string `json:"error"`
			Interval int    `json:"interval"`
		}
		err := f.post(ctx, "/login/oauth/access_token", url.Values{"client_id": {f.ClientID}, "device_code": {dc.DeviceCode},
			"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}, &r)
		if err != nil {
			return nil, fmt.Errorf("github login: %w", err)
		}
		switch r.Error {
		case "":
			if r.AccessToken == "" {
				return nil, errors.New("github login: empty token")
			}
			r.Token.CreatedAt = time.Now().UTC()
			return &r.Token, nil
		case "authorization_pending":
		case "slow_down":
			if r.Interval > 0 {
				interval = time.Duration(r.Interval) * time.Second
			} else {
				interval += 5 * time.Second
			}
		case "expired_token":
			return nil, ErrExpired
		case "access_denied":
			return nil, ErrDenied
		default:
			return nil, fmt.Errorf("github login: %s", r.Error)
		}
	}
}

// TokenPath is where the token lives in the user's data dir.
func TokenPath(dataDir string) string { return filepath.Join(dataDir, "github-token.json") }

// SaveToken writes the token readable by the user only (0600).
func SaveToken(dataDir string, t *Token) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	p := TokenPath(dataDir)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadToken returns the stored token, or nil when logged out.
func LoadToken(dataDir string) (*Token, error) {
	b, err := os.ReadFile(TokenPath(dataDir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t Token
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	if t.AccessToken == "" {
		return nil, nil
	}
	return &t, nil
}

// DeleteToken logs out (removes the stored token).
func DeleteToken(dataDir string) error {
	err := os.Remove(TokenPath(dataDir))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// GitHub is the small API surface the app uses on behalf of a logged-in user.
type GitHub struct {
	HTTP  *httpx.Client
	API   string // default https://api.github.com
	Repo  string // default DefaultRepo
	Token string
}

func (g *GitHub) defaults() {
	if g.API == "" {
		g.API = "https://api.github.com"
	}
	if g.Repo == "" {
		g.Repo = DefaultRepo
	}
	if g.HTTP == nil {
		g.HTTP = httpx.New(httpx.Options{})
	}
}

func (g *GitHub) headers() []httpx.Option {
	return []httpx.Option{httpx.NoCache(), httpx.WithHeader("Accept", "application/vnd.github+json"),
		httpx.WithHeader("Authorization", "Bearer "+g.Token), httpx.WithHeader("X-GitHub-Api-Version", "2022-11-28")}
}

func (g *GitHub) call(ctx context.Context, method, path string, in, out any) error {
	g.defaults()
	if g.Token == "" {
		return errors.New("not logged in to GitHub (run lacuna login)")
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	var resp *httpx.Response
	var err error
	if method == "GET" {
		resp, err = g.HTTP.Get(ctx, g.API+path, g.headers()...)
	} else {
		resp, err = g.HTTP.Do(ctx, method, g.API+path, body, append(g.headers(), httpx.WithHeader("Content-Type", "application/json"))...)
	}
	if err != nil {
		return err
	}
	if out != nil && len(resp.Body) > 0 {
		return json.Unmarshal(resp.Body, out)
	}
	return nil
}

// User returns the login of the token's owner.
func (g *GitHub) User(ctx context.Context) (string, error) {
	var u struct {
		Login string `json:"login"`
	}
	if err := g.call(ctx, "GET", "/user", nil, &u); err != nil {
		return "", err
	}
	return u.Login, nil
}

// Draft is an issue the app is about to open.
type Draft struct {
	Kind   Kind
	Title  string            // without the kind prefix
	Values map[string]string // by form field id
}

// FullTitle returns the full issue title.
func (d Draft) FullTitle() string { return d.Kind.TitlePrefix() + strings.TrimSpace(d.Title) }

// CreateIssue opens a contribution issue whose body parses exactly like the web form's.
// The license box is ticked by the caller's UI consent (Values["license"] = "- [X] ...").
func (g *GitHub) CreateIssue(ctx context.Context, d Draft) (Issue, error) {
	var is Issue
	if FieldsOf(d.Kind) == nil {
		return is, fmt.Errorf("unknown contribution kind %q", d.Kind)
	}
	in := map[string]any{"title": d.FullTitle(), "body": RenderBody(d.Kind, d.Values),
		"labels": []string{LabelContribution, string(d.Kind)}}
	err := g.call(ctx, "POST", "/repos/"+g.repo()+"/issues", in, &is)
	return is, err
}

func (g *GitHub) repo() string {
	g.defaults()
	return g.Repo
}

// ReactionContents are GitHub's reaction names.
var ReactionContents = []string{"+1", "-1", "laugh", "confused", "heart", "hooray", "rocket", "eyes"}

// React adds the user's reaction (e.g. "+1", "-1", "heart") to issue n and returns its id.
func (g *GitHub) React(ctx context.Context, n int, content string) (int64, error) {
	if !oneOf(content, ReactionContents) {
		return 0, fmt.Errorf("unknown reaction %q", content)
	}
	var r struct {
		ID int64 `json:"id"`
	}
	err := g.call(ctx, "POST", "/repos/"+g.repo()+"/issues/"+strconv.Itoa(n)+"/reactions", map[string]string{"content": content}, &r)
	return r.ID, err
}

// Unreact removes one of the user's reactions from issue n.
func (g *GitHub) Unreact(ctx context.Context, n int, reactionID int64) error {
	return g.call(ctx, "DELETE", fmt.Sprintf("/repos/%s/issues/%d/reactions/%d", g.repo(), n, reactionID), nil, nil)
}

// VoteTitle is the title of the vote issue for target (the target id in brackets makes it findable).
func VoteTitle(t VoteTarget, label string) string {
	label = oneLine(label)
	if len([]rune(label)) > 120 {
		label = string([]rune(label)[:120]) + "…"
	}
	return KindVote.TitlePrefix() + label + " [" + t.String() + "]"
}

// FindVoteIssue searches the repo for the vote issue of target; 0 if none exists.
func (g *GitHub) FindVoteIssue(ctx context.Context, t VoteTarget) (int, error) {
	q := fmt.Sprintf(`repo:%s is:issue in:title "[%s]"`, g.repo(), t.String())
	var res struct {
		Items []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
			State  string `json:"state"`
		} `json:"items"`
	}
	if err := g.call(ctx, "GET", "/search/issues?q="+url.QueryEscape(q)+"&per_page=20", nil, &res); err != nil {
		return 0, err
	}
	best := 0
	for _, it := range res.Items {
		if strings.HasPrefix(it.Title, KindVote.TitlePrefix()) && strings.HasSuffix(it.Title, "["+t.String()+"]") && it.State == "open" {
			if best == 0 || it.Number < best {
				best = it.Number
			}
		}
	}
	return best, nil
}

// Vote reacts on target's vote issue (👍 for up, 👎 for down), opening the issue first if
// nobody voted on target yet. It returns the issue number.
func (g *GitHub) Vote(ctx context.Context, t VoteTarget, label string, up bool) (int, error) {
	n, _, err := g.CastVote(ctx, t, label, up)
	return n, err
}

// CastVote is Vote that also returns the reaction id (to take the vote back with Unreact).
func (g *GitHub) CastVote(ctx context.Context, t VoteTarget, label string, up bool) (int, int64, error) {
	n, err := g.FindVoteIssue(ctx, t)
	if err != nil {
		return 0, 0, err
	}
	if n == 0 {
		is, err := g.CreateIssue(ctx, Draft{Kind: KindVote, Title: strings.TrimPrefix(VoteTitle(t, label), KindVote.TitlePrefix()),
			Values: map[string]string{"target": "`" + t.String() + "`"}})
		if err != nil {
			return 0, 0, err
		}
		n = is.Number
	}
	content := "+1"
	if !up {
		content = "-1"
	}
	id, err := g.React(ctx, n, content)
	return n, id, err
}

// LicenseConsent renders a ticked license box for kind k (the user agreed in the app).
func LicenseConsent(k Kind) string {
	if k == KindProblem {
		return "- [X] I license this contribution under CC BY 4.0 and it contains no biology."
	}
	return "- [X] I license this contribution under CC BY 4.0."
}
