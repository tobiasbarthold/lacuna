package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

// DefaultModel is the production encoder (chosen by measurement, docs/embeddings.md).
const DefaultModel = "potion-science-32M"

// ReleaseBase is where model files are published (scripts/publish-model.sh); a var for tests.
var ReleaseBase = "https://github.com/tobiasbarthold/lacuna/releases/download/models/"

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
	resp, err := client.Get(ctx, ReleaseBase+"model-"+name, httpx.NoCache())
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
