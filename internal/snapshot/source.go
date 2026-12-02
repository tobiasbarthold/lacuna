package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// ReleaseAPI is the GitHub REST URL of the release holding the daily snapshot. The
// browser URL github.com/<o>/<r>/releases/download/... is disallowed by github.com's
// robots.txt, so assets are fetched via the API (which redirects to the asset host).
const ReleaseAPI = "https://api.github.com/repos/tobiasbarthold/lacuna/releases/tags/data-latest"

// Source delivers snapshot assets by name.
type Source interface {
	// Fetch stores asset name at dst and returns its size.
	Fetch(ctx context.Context, name, dst string) (int64, error)
	String() string
}

// NewSource picks a source for loc: "" → the GitHub release (ReleaseAPI), an
// api.github.com release URL, any other http(s) base URL (assets at <base>/<name>), or a
// local directory (file:// or a plain path).
func NewSource(loc string, client *httpx.Client, token string) (Source, error) {
	if loc == "" {
		loc = ReleaseAPI
	}
	if client == nil {
		client = httpx.New(httpx.Options{})
	}
	switch {
	case strings.HasPrefix(loc, "https://api.github.com/repos/") && strings.Contains(loc, "/releases/"):
		return &GitHubRelease{API: loc, Client: client, Token: token}, nil
	case strings.HasPrefix(loc, "http://") || strings.HasPrefix(loc, "https://"):
		return &HTTPSource{Base: strings.TrimSuffix(loc, "/"), Client: client}, nil
	case strings.HasPrefix(loc, "file://"):
		u, err := url.Parse(loc)
		if err != nil {
			return nil, err
		}
		return DirSource(u.Path), nil
	default:
		return DirSource(loc), nil
	}
}

// DirSource reads assets from a local directory (e.g. a `lacuna snapshot build` output).
type DirSource string

// Fetch copies the asset.
func (d DirSource) Fetch(ctx context.Context, name, dst string) (int64, error) {
	if !safeName(name) {
		return 0, fmt.Errorf("bad asset name %q", name)
	}
	src := filepath.Join(string(d), name)
	if err := copyFile(src, dst); err != nil {
		return 0, err
	}
	fi, err := os.Stat(dst)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func (d DirSource) String() string { return "dir " + string(d) }

// HTTPSource downloads <Base>/<name>.
type HTTPSource struct {
	Base   string
	Client *httpx.Client
}

// Fetch downloads the asset.
func (h *HTTPSource) Fetch(ctx context.Context, name, dst string) (int64, error) {
	if !safeName(name) {
		return 0, fmt.Errorf("bad asset name %q", name)
	}
	return h.Client.DownloadFile(ctx, h.Base+"/"+url.PathEscape(name), dst)
}

func (h *HTTPSource) String() string { return h.Base }

// GitHubRelease downloads release assets through the GitHub REST API.
type GitHubRelease struct {
	API    string // .../releases/tags/<tag>
	Client *httpx.Client
	Token  string // optional (GITHUB_TOKEN in Actions: higher rate limit)

	once   sync.Once
	assets map[string]string // name → API asset URL
	err    error
}

func (g *GitHubRelease) auth() []httpx.Option {
	if g.Token == "" {
		return nil
	}
	return []httpx.Option{httpx.WithHeader("Authorization", "Bearer "+g.Token)}
}

func (g *GitHubRelease) load(ctx context.Context) error {
	g.once.Do(func() {
		resp, err := g.Client.Get(ctx, g.API, append(g.auth(), httpx.NoCache(),
			httpx.WithHeader("Accept", "application/vnd.github+json"))...)
		if err != nil {
			g.err = fmt.Errorf("release %s: %w", g.API, err)
			return
		}
		var rel struct {
			Assets []struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			} `json:"assets"`
		}
		if err := json.Unmarshal(resp.Body, &rel); err != nil {
			g.err = fmt.Errorf("release %s: %w", g.API, err)
			return
		}
		g.assets = map[string]string{}
		for _, a := range rel.Assets {
			g.assets[a.Name] = a.URL
		}
	})
	return g.err
}

// Fetch downloads the asset via its API URL (Accept: application/octet-stream).
func (g *GitHubRelease) Fetch(ctx context.Context, name, dst string) (int64, error) {
	if err := g.load(ctx); err != nil {
		return 0, err
	}
	u, ok := g.assets[name]
	if !ok {
		return 0, fmt.Errorf("release has no asset %q", name)
	}
	return g.Client.DownloadFile(ctx, u, dst, append(g.auth(), httpx.WithHeader("Accept", "application/octet-stream"))...)
}

func (g *GitHubRelease) String() string { return g.API }
