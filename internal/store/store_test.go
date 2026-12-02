package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/model"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrateIdempotent(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		s, err := Open(ctx, filepath.Join(dir, "x.db"))
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.SchemaVersion(ctx)
		if err != nil || v != len(migrations) {
			t.Fatalf("version %d err %v", v, err)
		}
		s.Close()
	}
}

func TestAllTablesExist(t *testing.T) {
	s := openTest(t)
	want := append([]string{"meta", "items", "item_aliases", "item_sources", "signals", "problems", "problem_aliases", "problem_records",
		"edges", "vectors", "scores", "items_fts", "problems_fts"}, LocalOnlyTables...)
	for _, tbl := range want {
		var n int
		if err := s.DB.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name = ?", tbl).Scan(&n); err != nil || n != 1 {
			t.Errorf("table %s missing (n=%d err=%v)", tbl, n, err)
		}
	}
}

func TestMeta(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	if v, _ := s.GetMeta(ctx, "k"); v != "" {
		t.Fatal("expected empty")
	}
	if err := s.SetMeta(ctx, "k", "1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta(ctx, "k", "2"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.GetMeta(ctx, "k"); v != "2" {
		t.Fatalf("got %q", v)
	}
}

func TestSaveGetRenameSearch(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	it := model.Item{
		ID: "url:abc", Kind: model.KindPost, Title: "Sparse autoencoders for chromodynamics", Summary: "We study lattice QCD.",
		URL: "https://example.org/x", PublishedAt: now.Add(-time.Hour), Fields: []model.Field{model.FieldPhysics},
		Sources: []model.SourceRef{{Source: "hn", Ref: "1", SeenAt: now}}, Signals: map[string]float64{"hn_points": 10},
		Aliases: []string{"url:alt"},
	}
	if err := SaveItem(ctx, s.DB, it, "https://example.org/x", it.Signals, now); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetItem(ctx, "url:abc")
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if got.Title != it.Title || got.Signals["hn_points"] != 10 || len(got.Sources) != 1 || len(got.Aliases) != 1 {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
	if id, ok, _ := ResolveKey(ctx, s.DB, "url:alt"); !ok || id != "url:abc" {
		t.Fatalf("alias resolve: %q %v", id, ok)
	}
	res, err := s.SearchItems(ctx, "chromodynamics", 10)
	if err != nil || len(res) != 1 {
		t.Fatalf("search: %v %d", err, len(res))
	}
	// Rename to a stronger id and save merged.
	if err := RenameItem(ctx, s.DB, "url:abc", "arxiv:2612.00001"); err != nil {
		t.Fatal(err)
	}
	got.ID = "arxiv:2612.00001"
	got.Kind = model.KindPaper
	got.Title = "Sparse autoencoders for quantum chromodynamics"
	got.Sources = append(got.Sources, model.SourceRef{Source: "arxiv", Ref: "2612.00001", SeenAt: now})
	if err := SaveItem(ctx, s.DB, got, "https://arxiv.org/abs/2612.00001", nil, now); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"url:abc", "url:alt", "arxiv:2612.00001"} {
		if id, ok, _ := ResolveKey(ctx, s.DB, key); !ok || id != "arxiv:2612.00001" {
			t.Fatalf("resolve %s: %q %v", key, id, ok)
		}
	}
	var n int
	s.DB.QueryRow("SELECT COUNT(*) FROM signals WHERE item_id = 'arxiv:2612.00001'").Scan(&n)
	if n != 1 {
		t.Fatalf("signals moved: %d", n)
	}
	s.DB.QueryRow("SELECT COUNT(*) FROM item_sources WHERE item_id = 'arxiv:2612.00001'").Scan(&n)
	if n != 2 {
		t.Fatalf("sources: %d", n)
	}
	if c, _ := s.CountItems(ctx); c != 1 {
		t.Fatalf("items: %d", c)
	}
	if c, _ := s.CountMultiSource(ctx); c != 1 {
		t.Fatalf("multi: %d", c)
	}
	res, _ = s.SearchItems(ctx, "quantum chromodynamics", 10)
	if len(res) != 1 || res[0].ID != "arxiv:2612.00001" {
		t.Fatalf("search after update: %+v", res)
	}
	// FTS injection-safe.
	if _, err := s.SearchItems(ctx, `"unbalanced AND (`, 5); err != nil {
		t.Fatalf("fts injection: %v", err)
	}
}

func TestProblemsFTS(t *testing.T) {
	s := openTest(t)
	if _, err := s.DB.Exec(`INSERT INTO problems(id, title, statement) VALUES('erdos:1', 'Sum-free sets', 'Every set of integers contains a large sum-free subset?')`); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := s.DB.QueryRow(`SELECT p.id FROM problems_fts f JOIN problems p ON p.rowid = f.rowid WHERE problems_fts MATCH 'integers'`).Scan(&id); err != nil || id != "erdos:1" {
		t.Fatalf("problems fts: %q %v", id, err)
	}
}
