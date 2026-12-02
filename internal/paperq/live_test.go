package paperq

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/httpx"
	"github.com/tobiasbarthold/lacuna/internal/llm"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// TestLiveExtract runs the extractor with a real local model on real papers without network
// access from Go: arXiv HTML pages downloaded beforehand (curl) are served from a directory.
//
//	LACUNA_PAPERQ_LIVE=ollama:qwen3:1.7b LACUNA_PAPERQ_HTML=<dir with <id>.html> LACUNA_PAPERQ_DB=<snapshot db> \
//	  go test ./internal/paperq -run TestLiveExtract -v
func TestLiveExtract(t *testing.T) {
	spec, dir, dbPath := os.Getenv("LACUNA_PAPERQ_LIVE"), os.Getenv("LACUNA_PAPERQ_HTML"), os.Getenv("LACUNA_PAPERQ_DB")
	if spec == "" || dir == "" || dbPath == "" {
		t.Skip("set LACUNA_PAPERQ_LIVE, LACUNA_PAPERQ_HTML and LACUNA_PAPERQ_DB")
	}
	ctx := context.Background()
	c, err := llm.ParseSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	c.URL = os.Getenv("LACUNA_LLM_URL")
	c.Timeout = 5 * time.Minute
	b, err := llm.New(c)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st := &store.Store{DB: db}
	files, _ := filepath.Glob(filepath.Join(dir, "*.html"))
	var items []model.Item
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".html")
		it, ok, err := st.GetItem(ctx, "arxiv:"+id)
		if err != nil || !ok {
			t.Logf("skip %s: %v", id, err)
			continue
		}
		items = append(items, it)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			w.Write([]byte("User-agent: *\nAllow: /html\n"))
			return
		}
		http.ServeFile(w, r, filepath.Join(dir, strings.TrimPrefix(r.URL.Path, "/html/")+".html"))
	}))
	defer srv.Close()
	old := HTMLBase
	HTMLBase = srv.URL + "/html/"
	defer func() { HTMLBase = old }()
	s := New(func(context.Context) ([]model.Item, error) { return items, nil }, Options{
		LLM: b, HTTP: httpx.New(httpx.Options{DefaultInterval: time.Millisecond}), MaxLLM: len(items),
		Logf: t.Logf,
	})
	start := time.Now()
	recs, err := s.Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d papers -> %d questions in %v (%+v)", b.Name(), len(items), len(recs), time.Since(start).Round(time.Second), s.Stats)
	for _, r := range recs {
		t.Logf("%s [%s, %s, %s]\n    Q: %s\n    evidence: %v", r.ID, r.Meta["extractor"], r.License, r.Meta["question_kind"], r.Statement, r.Meta["evidence"])
	}
}
