package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// DefaultModel is the production encoder (chosen by measurement, docs/embeddings.md).
const DefaultModel = "potion-science-32M"

// ReleaseAPI is the GitHub API URL of the release holding the model files
// (scripts/publish-model.sh); a var for tests. The browser URL
// github.com/<owner>/<repo>/releases/download/... is disallowed for robots by
// github.com/robots.txt (Disallow: /*/*/download/*), so the asset is fetched via the
// REST API (api.github.com has no robots.txt), which redirects to the asset host.
var ReleaseAPI = "https://api.github.com/repos/tobiasbarthold/lacuna/releases/tags/models"

// ModelInfo pins a published model file.
type ModelInfo struct {
	Source string // upstream Hugging Face repo
	SHA256 string
	Size   int64
}

// Models lists the published model files.
var Models = map[string]ModelInfo{
	"potion-science-32M": {Source: "minishlab/potion-science-32M", SHA256: "a4ace8e4debc869d35024bfd79ba20e58f33762ba0ae67c1d3eb4b4b1686acde", Size: 33519543},
}

// ModelPath is where model name lives under dataDir.
func ModelPath(dataDir, name string) string {
	return filepath.Join(dataDir, "models", "model-"+name)
}

// Ensure returns the local path of model name, downloading it from the GitHub release
// on first use and verifying its sha256. client may be nil (a default httpx client is used).
func Ensure(ctx context.Context, client *httpx.Client, dataDir, name string) (string, error) {
	info, ok := Models[name]
	if !ok {
		return "", fmt.Errorf("embed: unknown model %q", name)
	}
	p := ModelPath(dataDir, name)
	if fileSHA256(p) == info.SHA256 {
		return p, nil
	}
	if client == nil {
		client = httpx.New(httpx.Options{
			MaxBodyBytes: 512 << 20,
		})
	}
	var auth []httpx.Option
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
		auth = append(auth, httpx.WithHeader("Authorization", "Bearer "+tok))
	}
	rel, err := client.Get(ctx, ReleaseAPI, append(auth, httpx.NoCache(), httpx.WithHeader("Accept", "application/vnd.github+json"))...)
	if err != nil {
		return "", fmt.Errorf("embed: model release: %w", err)
	}
	var release struct {
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(rel.Body, &release); err != nil {
		return "", fmt.Errorf("embed: model release: %w", err)
	}
	assetURL := ""
	for _, a := range release.Assets {
		if a.Name == "model-"+name {
			assetURL = a.URL
		}
	}
	if assetURL == "" {
		return "", fmt.Errorf("embed: release has no asset model-%s", name)
	}
	resp, err := client.Get(ctx, assetURL, append(auth, httpx.NoCache(), httpx.WithHeader("Accept", "application/octet-stream"))...)
	if err != nil {
		return "", fmt.Errorf("embed: download model %s: %w", name, err)
	}
	sum := sha256.Sum256(resp.Body)
	if got := hex.EncodeToString(sum[:]); got != info.SHA256 {
		return "", fmt.Errorf("embed: model %s: sha256 %s, want %s", name, got, info.SHA256)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", p, time.Now().UnixNano())
	if err := os.WriteFile(tmp, resp.Body, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return p, nil
}

func fileSHA256(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var (
	loadMu sync.Mutex
	loaded = map[string]*Model{}
)

// LoadDefault ensures and loads model name once per process (cached).
func LoadDefault(ctx context.Context, client *httpx.Client, dataDir, name string) (*Model, error) {
	if name == "" {
		name = DefaultModel
	}
	loadMu.Lock()
	defer loadMu.Unlock()
	key := dataDir + "\x00" + name
	if m := loaded[key]; m != nil {
		return m, nil
	}
	p, err := Ensure(ctx, client, dataDir, name)
	if err != nil {
		return nil, err
	}
	m, err := Load(p)
	if err != nil {
		return nil, err
	}
	loaded[key] = m
	return m, nil
}
