package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
)

func TestEnsureDownloadsAndVerifies(t *testing.T) {
	body := []byte("LCNEMB01 fake model bytes")
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/model-fake" && r.URL.Path != "/model-fake-bad" {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	oldBase := ReleaseBase
	ReleaseBase = srv.URL + "/"
	defer func() { ReleaseBase = oldBase }()
	sum := sha256.Sum256(body)
	Models["fake"] = ModelInfo{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}
	Models["fake-bad"] = ModelInfo{SHA256: "00"}
	defer delete(Models, "fake")
	defer delete(Models, "fake-bad")

	client := httpx.New(httpx.Options{IgnoreRobots: true, MaxRetries: 1})
	dir := t.TempDir()
	p, err := Ensure(context.Background(), client, dir, "fake")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(body) || p != ModelPath(dir, "fake") {
		t.Fatalf("file %s: %q", p, b)
	}
	if _, err := Ensure(context.Background(), client, dir, "fake"); err != nil || hits != 1 {
		t.Fatalf("second Ensure must use the local file: hits=%d err=%v", hits, err)
	}
	if _, err := Ensure(context.Background(), client, dir, "fake-bad"); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("sha256 mismatch must fail: %v", err)
	}
	if _, err := os.Stat(ModelPath(dir, "fake-bad")); err == nil {
		t.Fatal("a file failing verification must not be kept")
	}
	if _, err := Ensure(context.Background(), client, dir, "nope"); err == nil {
		t.Fatal("unknown model must fail")
	}
}
