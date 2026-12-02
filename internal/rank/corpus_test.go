package rank

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/tobiasbarthold/lacuna/internal/corpus"
	"github.com/tobiasbarthold/lacuna/internal/embed"
	"github.com/tobiasbarthold/lacuna/internal/model"
	"github.com/tobiasbarthold/lacuna/internal/store"
)

// The arXiv reference corpus (review I3): without it, papers whose 90-day window starts before
// the DB's first paper use the training medians; once a corpus covers those windows, exactly
// these papers are rescored; a rerun with the same corpus rescores only recent social papers; papers whose window
// was covered keep their scores (same vectors in DB and corpus).
func TestCorpusCoverageRescoring(t *testing.T) {
	ctx := context.Background()
	st, _ := fixtureDB(t)
	opt := Options{Logf: t.Logf}
	s1, err := Run(ctx, st, opt)
	if err != nil {
		t.Fatal(err)
	}
	before := dumpScores(t, st)

	// Corpus = the DB's paper vectors (+ fields) under their feed days, covering 300 days back.
	c, err := corpus.Open(ctx, filepath.Join(t.TempDir(), "corpus.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rows, err := st.DB.Query(`SELECT i.id, i.published_at, i.fields, v.blob FROM items i JOIN vectors v ON v.owner_kind = 'item' AND v.owner_id = i.id
		WHERE i.kind = 'paper' AND v.model = ?`, embed.DefaultModel)
	if err != nil {
		t.Fatal(err)
	}
	first, last := int64(1<<40), int64(0)
	n := 0
	for rows.Next() {
		var id, fields string
		var pub int64
		var blob []byte
		if err := rows.Scan(&id, &pub, &fields, &blob); err != nil {
			t.Fatal(err)
		}
		d := floorDiv(pub, day)
		first, last = min(first, d), max(last, d)
		if _, err := c.DB.Exec(`INSERT INTO papers(id, day, fields, model, blob) VALUES(?,?,?,?,?)`, id, d, fields, embed.DefaultModel, blob); err != nil {
			t.Fatal(err)
		}
		n++
	}
	rows.Close()
	until := time.Unix((last+10)*day, 0).UTC().Format("2006-01-02")
	for k, v := range map[string]string{corpus.MetaCoveredFrom: fmt.Sprint(first - 300), corpus.MetaHarvestedUntil: until, corpus.MetaModel: embed.DefaultModel} {
		if _, err := c.DB.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	// Papers whose window was not covered by the DB alone (window start before its first day).
	back := int64(90 + AnnounceSlackDays)
	var uncovered []string
	rows, _ = st.DB.Query(`SELECT id, published_at FROM items WHERE kind = 'paper'`)
	for rows.Next() {
		var id string
		var pub int64
		rows.Scan(&id, &pub)
		if floorDiv(pub, day)-back < first {
			uncovered = append(uncovered, id)
		}
	}
	rows.Close()
	if len(uncovered) == 0 || len(uncovered) == n {
		t.Fatalf("fixture: %d of %d papers uncovered", len(uncovered), n)
	}

	opt.Corpus = c
	s2, err := Run(ctx, st, opt)
	if err != nil {
		t.Fatal(err)
	}
	// Rescored: the uncovered papers plus recent papers with HN/HF sightings (always rescored).
	recentSocial, recentAll := 0, 0
	for _, it := range mustItems(t, st) {
		if it.Kind == model.KindPaper && paperDay(it) >= floorDiv(s2.RefTime.Unix(), day)-RescoreDays && hasSocial(it) {
			recentAll++
			if paperDay(it)-back >= first {
				recentSocial++
			}
		}
	}
	if got := s2.Kinds[model.KindPaper].Rescored; got != len(uncovered)+recentSocial {
		t.Fatalf("rescored %d papers with the corpus, want %d uncovered + %d recent social (first run %d)", got, len(uncovered), recentSocial, s1.Kinds[model.KindPaper].Rescored)
	}
	after := dumpScores(t, st)
	changed := 0
	for _, id := range uncovered {
		if after["item|"+id+"|raw"] != before["item|"+id+"|raw"] {
			changed++
		}
	}
	if changed < len(uncovered)/2 {
		t.Fatalf("only %d of %d rescored papers changed", changed, len(uncovered))
	}
	for k, v := range before {
		if len(k) > 5 && k[len(k)-4:] == "|raw" && after[k] != v {
			id := k[5 : len(k)-4]
			covered := true
			for _, u := range uncovered {
				if u == id {
					covered = false
				}
			}
			if covered {
				t.Errorf("covered paper %s changed: %v -> %v", id, v, after[k])
			}
		}
	}
	s3, err := Run(ctx, st, opt)
	if err != nil {
		t.Fatal(err)
	}
	if got := s3.Kinds[model.KindPaper].Rescored; got != recentAll {
		t.Fatalf("rerun with the same corpus rescored %d papers, want only the %d recent ones with HN/HF sightings", got, recentAll)
	}
	js, err := st.GetMeta(ctx, MetaPaperFeatureStats)
	var stats map[string]map[string]any
	if err != nil || json.Unmarshal([]byte(js), &stats) != nil || len(stats) == 0 {
		t.Fatalf("feature stats %q %v", js, err)
	}
	t.Logf("feature stats: %s", js)
}

func mustItems(t *testing.T, st *store.Store) []*itemRow {
	t.Helper()
	items, _, err := loadItems(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	return items
}
