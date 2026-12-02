package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// TestLinkCommandOffline runs `lacuna link` and `lacuna link --query` on a fixture DB with
// the real model file when it is available locally (pipeline/embed/models, built by
// scripts/publish-model.sh); no network.
func TestLinkCommandOffline(t *testing.T) {
	mf := filepath.Join("..", "..", "pipeline", "embed", "models", "model-potion-science-32M")
	if _, err := os.Stat(mf); err != nil {
		t.Skip("model file not built locally")
	}
	ctx := context.Background()
	dir := t.TempDir()
	db := filepath.Join(dir, "lacuna.db")
	st, err := store.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := store.SaveProblems(ctx, st.DB, []model.Problem{
		{ID: "wiki:warp", Title: "Warp drive", Statement: "Can a faster-than-light warp drive (Alcubierre metric) exist with positive energy?"},
		{ID: "wiki:twin", Title: "Twin prime conjecture", Statement: "Are there infinitely many primes p such that p + 2 is prime?"},
	}, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveItem(ctx, st.DB, model.Item{ID: "arxiv:2612.00001", Kind: model.KindPaper, Title: "Positive-energy warp drive spacetimes",
		Summary: "We construct Alcubierre-type warp drive metrics satisfying the weak energy condition.", PublishedAt: now.Add(-48 * time.Hour),
		Fields: []model.Field{model.FieldPhysics}}, "", nil, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	st.Close()
	var out, errb bytes.Buffer
	if code := run(ctx, []string{"link", "--db", db, "--model-file", mf, "--data-dir", dir}, &out, &errb); code != 0 {
		t.Fatalf("link: code %d: %s %s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "embedded: 1 items, 2 problems") || !strings.Contains(out.String(), "pagerank: 2 problems") {
		t.Fatalf("link output: %s", out.String())
	}
	out.Reset()
	if code := run(ctx, []string{"link", "--db", db, "--model-file", mf, "--data-dir", dir, "--query", "Alcubierre warp drive"}, &out, &errb); code != 0 {
		t.Fatalf("query: code %d: %s", code, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 || !strings.Contains(lines[1], "wiki:warp") {
		t.Fatalf("query output: %s", out.String())
	}
}
